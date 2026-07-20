package subprocess

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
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
