package vm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"bubble/internal/config"
	"bubble/internal/subprocess"
)

const SessionLogDelimiterPrefix = "--- container "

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

func ImageMarkerIsCurrent(vmName string, cfg config.Config) (bool, error) {
	return imageMarkerIsCurrent(vmName, hydrateFromMarker(cfg))
}

func ImageMarkerSelection(cfg config.Config) (string, error) {
	return imageMarkerLine(cfg, markerLineSelection)
}

func ImageMarkerPresets(cfg config.Config) ([]string, error) {
	line, err := imageMarkerLine(cfg, markerLineSelection)
	return parseSelectionLine(line), err
}

func ImageMarkerDockerfile(cfg config.Config) (string, error) {
	return imageMarkerLine(cfg, markerLineDockerfile)
}

func imageMarkerLine(cfg config.Config, line int) (string, error) {
	data, err := os.ReadFile(cfg.ImageBuiltMarkerPath())
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	return markerLine(data, line), nil
}

func ImageExists(vmName string, cfg config.Config) (bool, error) {
	if _, err := queryVM(vmName, "sudo", "nerdctl", "image", "inspect", imageTagFor(vmName, cfg)); err != nil {
		if errors.Is(err, ErrVMNotAnswering) {
			return false, err
		}
		return false, nil
	}
	return true, nil
}

func IsProvisioned(name string) (bool, error) {
	return checkSentinel(name)
}

func SessionContainerLogs(vmName, sessionLabel string) ([]byte, error) {
	idOut, err := answerFromVM(vmName, "sudo", "nerdctl", "ps", "--filter", "label=bubble.session="+sessionLabel, "--format", "{{.ID}}")
	if err != nil {
		return nil, subprocess.WrapExitError("Failed to find live session container", idOut, err)
	}

	var out []byte
	for _, id := range sessionContainerIDs(idOut) {
		logsOut, err := queryVM(vmName, "sudo", "nerdctl", "logs", id)
		if err != nil {
			return nil, subprocess.WrapExitError("Failed to read session container logs", logsOut, err)
		}
		out = append(out, []byte(SessionLogDelimiterPrefix+id+" ---\n")...)
		out = append(out, logsOut...)
	}
	return out, nil
}

func sessionContainerIDs(idOut []byte) []string {
	return strings.Fields(string(idOut))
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
