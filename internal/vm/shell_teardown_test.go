package vm

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"bubble/internal/config"

	"github.com/stretchr/testify/require"
	"golang.org/x/term"
)

type shellSession struct {
	sigs     chan<- os.Signal
	result   <-chan error
	argv     *[]string
	restored *bool
	output   *bytes.Buffer
}

func startShellSession(t *testing.T, script string, cleanup func(restored bool) ([]byte, error)) shellSession {
	t.Helper()
	var removed []string
	stubRunContainerCommandDeps(t, &removed)
	origMakeRaw, origRestore := termMakeRaw, termRestore
	t.Cleanup(func() { termMakeRaw, termRestore = origMakeRaw, origRestore })
	restored := false
	termMakeRaw = func(int) (*term.State, error) { return nil, nil }
	termRestore = func(int, *term.State) error { restored = true; return nil }
	newContainerName = func(_ config.Config, kind string) (string, error) { return "bubble-test-" + kind + "-abc", nil }
	registered := make(chan chan<- os.Signal, 1)
	notifyRunSignals = func(c chan<- os.Signal) { registered <- c }
	var argv []string
	execCommand = func(_ string, args ...string) *exec.Cmd {
		argv = args
		return exec.Command("sh", "-c", script)
	}
	runCleanupExec = func(context.Context, string, ...string) ([]byte, error) { return cleanup(restored) }
	cfg := bareRunArgsTestConfig(t, "bubble-testshell-0000000000000000", "wanderer")
	result := make(chan error, 1)
	started := make(chan struct{})
	var output bytes.Buffer
	stdout := writerFunc(func(p []byte) (int, error) {
		output.Write(p)
		if strings.Contains(string(p), "ready") {
			close(started)
		}
		return len(p), nil
	})
	go func() {
		result <- runContainerShell("bubble-testshell-0000000000000000", cfg, "", strings.NewReader(""), stdout, io.Discard)
	}()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the session never started")
	}
	return shellSession{sigs: <-registered, result: result, argv: &argv, restored: &restored, output: &output}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestRunContainerShell_SignalRemovesContainer(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGHUP, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			restoredFirst := false
			session := startShellSession(t, "echo ready; exec sleep 30", func(restored bool) ([]byte, error) {
				restoredFirst = restored
				return nil, nil
			})
			session.sigs <- sig
			err := awaitRun(t, session.result)
			require.ErrorContains(t, err, "bubble-test-shell-abc was removed")
			require.True(t, restoredFirst, "Ctrl-C only works during the cleanup once the terminal is restored")
			require.Equal(t, []string{"--", "sudo", "sh", "-c", startRunScript, "bubble-start", "bubble-test-shell-abc", "nerdctl", "run"}, (*session.argv)[2:11])
		})
	}
}

func TestRunContainerShell_TurnsOffModesAKilledProgramLeftOn(t *testing.T) {
	origTerminal := isTerminal
	t.Cleanup(func() { isTerminal = origTerminal })
	for _, terminal := range []bool{true, false} {
		isTerminal = func(io.Writer) bool { return terminal }
		session := startShellSession(t, "echo ready; exit 137", func(bool) ([]byte, error) { return nil, nil })
		require.Error(t, awaitRun(t, session.result))
		if terminal {
			require.True(t, strings.HasSuffix(session.output.String(), terminalModesOff))
		} else {
			require.NotContains(t, session.output.String(), "\x1b")
		}
	}
}

func TestRunContainerShell_CleanExitNeedsNoCleanup(t *testing.T) {
	session := startShellSession(t, "echo ready", func(bool) ([]byte, error) {
		t.Error("nerdctl has already removed the container of a session that exited with 0")
		return nil, nil
	})
	require.NoError(t, awaitRun(t, session.result))
	require.True(t, *session.restored)
}

func TestRunContainerShell_LostConnectionRemovesContainerAndKeepsExitCode(t *testing.T) {
	cleaned := false
	session := startShellSession(t, "echo ready; exit 255", func(bool) ([]byte, error) { cleaned = true; return nil, nil })
	var exitErr *exec.ExitError
	require.ErrorAs(t, awaitRun(t, session.result), &exitErr)
	require.Equal(t, 255, exitErr.ExitCode())
	require.True(t, cleaned)
}

func TestRunContainerShell_ReportsContainerItCouldNotRemove(t *testing.T) {
	session := startShellSession(t, "echo ready; exec sleep 30", func(bool) ([]byte, error) { return nil, fakeExitError(1) })
	session.sigs <- syscall.SIGTERM
	require.ErrorContains(t, awaitRun(t, session.result), "sudo nerdctl rm -f bubble-test-shell-abc")
}
