// Package subprocess provides the shared subprocess error-wrapping
// convention used by every bubble command that shells out to an external
// binary (limactl, nerdctl, ...). It never swallows a failure — every
// checked subprocess error surfaces as a non-nil, human-readable error
// prefixed with "bubble: error: " (D-05/D-06, ERR-03).
package subprocess

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// WrapExitError wraps err (typically returned from an os/exec Output() or
// CombinedOutput() call) into a human-readable, "bubble: error: "-prefixed
// error that includes context, the subprocess's stderr (or, if stderr was
// empty, the underlying error's own message), and the exit code when err is
// an *exec.ExitError. Non-ExitError failures (binary not found, permission
// denied, failed to start, etc.) are wrapped with %w so errors.Is/As still
// unwraps to the original error.
//
// A nil err always returns nil — a zero exit code is never treated as a
// failure.
func WrapExitError(context string, err error) error {
	if err == nil {
		return nil
	}

	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		stderr := strings.TrimSpace(string(exitErr.Stderr))
		if stderr == "" {
			stderr = err.Error()
		}
		return fmt.Errorf("bubble: error: %s: %s (exit code %d)", context, stderr, exitErr.ExitCode())
	}

	return fmt.Errorf("bubble: error: %s: %w", context, err)
}

// SilentExitError signals that a subprocess (or an interactive session
// wrapping one) exited non-zero under its own steam — not because bubble
// itself failed to do its job. A caller that recognizes this type (via
// errors.As) should propagate Code as bubble's own process exit code
// without printing a "bubble: error:" line, and must never wrap it through
// WrapExitError.
type SilentExitError struct {
	Code int
}

// Error implements the error interface.
func (e *SilentExitError) Error() string {
	return fmt.Sprintf("exit code %d", e.Code)
}
