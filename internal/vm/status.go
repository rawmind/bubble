package vm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"bubble/internal/config"
	"bubble/internal/subprocess"
)

type Instance struct {
	State  string
	CPUs   string
	Memory string
	Disk   string
}

func InspectInstance(name string) (Instance, error) {
	out, err := runList(name)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && strings.Contains(string(exitErr.Stderr), "unmatched instances") {
			return Instance{State: string(stateNonexistent)}, nil
		}
		return Instance{}, subprocess.WrapExitError("Failed to inspect VM state", out, err)
	}

	var entry limaListEntry
	if err := json.NewDecoder(bytes.NewReader(out)).Decode(&entry); err != nil {
		return Instance{}, fmt.Errorf("bubble: error: could not parse limactl list output: %w", err)
	}

	switch entry.Status {
	case "Running":
		return Instance{
			State:  string(stateRunning),
			CPUs:   formatCPUs(entry.CPUs),
			Memory: humanizeBytes(entry.Memory),
			Disk:   humanizeBytes(entry.Disk),
		}, nil
	case "Stopped":
		return Instance{
			State:  string(stateStopped),
			CPUs:   formatCPUs(entry.Config.CPUs),
			Memory: entry.Config.Memory,
			Disk:   entry.Config.Disk,
		}, nil
	default:
		return Instance{State: string(stateUnexpected)}, nil
	}
}

func ImageMarkerIsCurrent(cfg config.Config) (bool, error) {
	return imageMarkerIsCurrent(cfg)
}

func ImageExists(vmName string, cfg config.Config) (bool, error) {
	if _, err := runShellExec(vmName, "sudo", "nerdctl", "image", "inspect", imageTagFor(vmName, cfg)); err != nil {
		return false, nil
	}
	return true, nil
}

func IsProvisioned(name string) (bool, error) {
	return checkSentinel(name)
}

func formatCPUs(n int) string {
	if n <= 0 {
		return "unknown"
	}
	return strconv.Itoa(n)
}

func humanizeBytes(b int64) string {
	if b <= 0 {
		return "unknown"
	}
	const gib = 1024 * 1024 * 1024
	return fmt.Sprintf("%.1f GiB", float64(b)/float64(gib))
}
