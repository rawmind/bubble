package vm

import (
	"errors"
	"fmt"
	"strings"

	"bubble/internal/subprocess"
)

var ErrSharedDestroyNeedsConfirmation = errors.New("bubble: error: destroying the shared VM requires confirmation")

func ListLiveSessions(vmName string) ([]string, error) {
	out, err := answerFromVM(vmName, "sudo", "nerdctl", "ps", "--filter", "label=bubble.session", "--format", "{{.Label \"bubble.session\"}}")
	if err != nil {
		return nil, subprocess.WrapExitError("Failed to list live shared sessions", out, err)
	}
	var sessions []string
	for _, line := range strings.Split(string(out), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			sessions = append(sessions, trimmed)
		}
	}
	return sessions, nil
}

func DestroyShared(confirmed bool) error {
	sessions, err := ListLiveSessions(SharedVMName)
	if err != nil {
		return err
	}
	if len(sessions) > 0 {
		return fmt.Errorf("bubble: error: refusing to destroy the shared VM while %d session(s) are live: %s", len(sessions), strings.Join(sessions, ", "))
	}
	if !confirmed {
		return ErrSharedDestroyNeedsConfirmation
	}
	stopBestEffort(SharedVMName)
	if out, err := runDestroy(SharedVMName); err != nil {
		return subprocess.WrapExitError("Failed to destroy shared VM", out, err)
	}
	return removeVMConfigEntities(SharedVMName)
}
