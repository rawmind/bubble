package vm

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"bubble/internal/readout"
)

var (
	startPatience     = time.Minute
	startCheckEvery   = 10 * time.Second
	startCheckTimeout = 15 * time.Second
	startReadyGrace   = 30 * time.Second
)

const vmReadyScript = `if [ -f /run/lima-boot-done ] && [ -f "` + guestSentinelPath + `" ]; then echo ready; elif [ -f "` + guestSetupFailedPath + `" ] && [ ! -f "` + guestSentinelPath + `" ]; then echo failed; fi`

type startWatch struct {
	name        string
	sink        io.Writer
	started     time.Time
	lastOutput  atomic.Int64
	vmIsUp      atomic.Bool
	setupFailed atomic.Bool
}

func newStartWatch(name string, sink io.Writer) *startWatch {
	now := time.Now()
	w := &startWatch{name: name, sink: sink, started: now}
	w.lastOutput.Store(now.UnixNano())
	return w
}

func (w *startWatch) Write(p []byte) (int, error) {
	w.lastOutput.Store(time.Now().UnixNano())
	if w.sink == nil {
		return len(p), nil
	}
	return w.sink.Write(p)
}

func (w *startWatch) userSawNothingFor() time.Duration {
	if w.sink == nil {
		return time.Since(w.started)
	}
	return time.Since(time.Unix(0, w.lastOutput.Load()))
}

func (w *startWatch) run(ctx context.Context, stopWaiting func()) {
	announced := false
	var readySince time.Time
	ticker := time.NewTicker(startCheckEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if time.Since(w.started) < startPatience {
			continue
		}
		answer := w.answer(ctx)
		if answer == "failed" && ctx.Err() == nil {
			w.setupFailed.Store(true)
			stopWaiting()
			return
		}
		if answer != "ready" {
			readySince = time.Time{}
			if !announced && ctx.Err() == nil && w.userSawNothingFor() >= startPatience {
				announced = true
				fmt.Fprintf(warnSink, "bubble: still waiting for sandbox VM %s to start...\n", w.name)
			}
			continue
		}
		if readySince.IsZero() {
			readySince = time.Now()
		}
		if time.Since(readySince) < startReadyGrace {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		w.vmIsUp.Store(true)
		stopWaiting()
		return
	}
}

func (w *startWatch) answer(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, startCheckTimeout)
	defer cancel()
	cmd := boundedCommand(ctx, "limactl", "shell", "--workdir", "/", w.name, "--", "sh", "-c", vmReadyScript)
	out, err := cmd.Output()
	if err = explainTimeout(ctx, startCheckTimeout, err); err != nil {
		slog.Debug("VM not reachable while starting", "name", w.name, "err", err)
		return ""
	}
	return strings.TrimSpace(string(out))
}

func setupLogTail(name string) string {
	out, err := answerFromVM(name, "sudo", "tail", "-n", "15", guestSetupLogPath)
	if err != nil || len(bytes.TrimSpace(out)) == 0 {
		return " Its log is " + guestSetupLogPath + " inside the VM."
	}
	return " The end of its log (" + guestSetupLogPath + " inside the VM):\n" + string(readout.Console(out))
}
