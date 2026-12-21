package vm

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"
)

var (
	startQuietPeriod  = time.Minute
	startCheckEvery   = 10 * time.Second
	startCheckTimeout = 15 * time.Second
	startReadyGrace   = 30 * time.Second
)

const vmReadyScript = `if [ -f /run/lima-boot-done ] && [ -f "` + guestSentinelPath + `" ]; then echo ready; fi`

type startWatch struct {
	name       string
	sink       io.Writer
	lastOutput atomic.Int64
	vmIsUp     atomic.Bool
}

func newStartWatch(name string, sink io.Writer) *startWatch {
	w := &startWatch{name: name, sink: sink}
	w.lastOutput.Store(time.Now().UnixNano())
	return w
}

func (w *startWatch) Write(p []byte) (int, error) {
	w.lastOutput.Store(time.Now().UnixNano())
	if w.sink == nil {
		return len(p), nil
	}
	return w.sink.Write(p)
}

func (w *startWatch) quietFor() time.Duration {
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
		if w.quietFor() < startQuietPeriod {
			readySince = time.Time{}
			continue
		}
		if !w.answersReady(ctx) {
			readySince = time.Time{}
			if !announced && ctx.Err() == nil {
				announced = true
				fmt.Fprintf(warnSink, "bubble: still waiting for sandbox VM %s to start; Lima has reported nothing for %s...\n", w.name, startQuietPeriod)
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

func (w *startWatch) answersReady(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, startCheckTimeout)
	defer cancel()
	cmd := boundedCommand(ctx, "limactl", "shell", "--workdir", "/", w.name, "--", "sh", "-c", vmReadyScript)
	out, err := cmd.Output()
	if err = explainTimeout(ctx, startCheckTimeout, err); err != nil {
		slog.Debug("VM not reachable while starting", "name", w.name, "err", err)
		return false
	}
	return strings.TrimSpace(string(out)) == "ready"
}
