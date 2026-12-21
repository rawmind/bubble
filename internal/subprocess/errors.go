package subprocess

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

func WrapExitError(context string, output []byte, err error) error {
	if err == nil {
		return nil
	}

	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		text := strings.TrimSpace(string(exitErr.Stderr))
		if text == "" {
			text = strings.TrimSpace(string(output))
		}
		if text == "" {
			text = err.Error()
		}
		return fmt.Errorf("bubble: error: %s: %s (exit code %d)", context, text, exitErr.ExitCode())
	}

	return fmt.Errorf("bubble: error: %s: %w", context, err)
}

type SilentExitError struct {
	Code int
}

func (e *SilentExitError) Error() string {
	return fmt.Sprintf("exit code %d", e.Code)
}

// BubbleFailureCode is the exit code for errors of bubble itself, as distinct
// from the exit code of the command it runs. It matches `docker run`.
const BubbleFailureCode = 125

type InterruptedError struct {
	Signal os.Signal
	Err    error
}

func (e *InterruptedError) Error() string { return e.Err.Error() }

func (e *InterruptedError) Unwrap() error { return e.Err }

// SignalExitCode follows the shell convention of 128 plus the signal number.
func SignalExitCode(sig os.Signal) int {
	if s, ok := sig.(syscall.Signal); ok {
		return 128 + int(s)
	}
	return BubbleFailureCode
}

// ExitCodeOf returns the exit code a finished command reported, or 128 plus
// the signal that killed it.
func ExitCodeOf(exitErr *exec.ExitError) int {
	if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return SignalExitCode(ws.Signal())
	}
	return exitErr.ExitCode()
}
