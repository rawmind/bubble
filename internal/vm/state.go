package vm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"bubble/internal/subprocess"
)

type instanceState string

const (
	stateNonexistent instanceState = "nonexistent"
	stateStopped     instanceState = "stopped"
	stateRunning     instanceState = "running"
	stateUnexpected  instanceState = "unexpected"
)

type limaListEntry struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	CPUs   int    `json:"cpus"`
	Memory int64  `json:"memory"`
	Disk   int64  `json:"disk"`
	Config struct {
		CPUs   int    `json:"cpus"`
		Memory string `json:"memory"`
		Disk   string `json:"disk"`
	} `json:"config"`
}

var runList = func(name string) ([]byte, error) {
	return exec.Command("limactl", "list", name, "--json").Output()
}

func InstanceExists(name string) (bool, error) {
	state, _, err := detectState(name)
	if err != nil {
		return false, err
	}
	return state != stateNonexistent, nil
}

func detectState(name string) (instanceState, string, error) {
	out, err := runList(name)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && strings.Contains(string(exitErr.Stderr), "unmatched instances") {
			return stateNonexistent, "", nil
		}
		return "", "", subprocess.WrapExitError("Failed to query VM state", out, err)
	}

	var entry limaListEntry
	if err := json.NewDecoder(bytes.NewReader(out)).Decode(&entry); err != nil {
		return "", "", fmt.Errorf("bubble: error: could not parse limactl list output: %w", err)
	}

	switch entry.Status {
	case "Running":
		return stateRunning, entry.Status, nil
	case "Stopped":
		return stateStopped, entry.Status, nil
	default:
		return stateUnexpected, entry.Status, nil
	}
}
