package vm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"sort"
	"strings"

	"bubble/internal/subprocess"
)

type FleetVM struct {
	Name   string
	Mode   string
	State  string
	CPUs   string
	Memory string
	Disk   string
}

var runListAll = func() ([]byte, error) {
	return exec.Command("limactl", "list", "--json").Output()
}

func ListBubbleInstances() ([]FleetVM, error) {
	out, err := runListAll()
	if err != nil {
		return nil, subprocess.WrapExitError("Failed to list VMs", out, err)
	}

	var fleet []FleetVM
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var entry limaListEntry
		decErr := dec.Decode(&entry)
		if decErr == io.EOF {
			break
		}
		if decErr != nil {
			return nil, fmt.Errorf("bubble: error: could not parse limactl list output: %w", decErr)
		}
		if !strings.HasPrefix(entry.Name, "bubble-") {
			continue
		}
		fleet = append(fleet, toFleetVM(entry))
	}

	sort.SliceStable(fleet, func(i, j int) bool {
		if fleet[i].Name == SharedVMName {
			return true
		}
		if fleet[j].Name == SharedVMName {
			return false
		}
		return fleet[i].Name < fleet[j].Name
	})

	return fleet, nil
}

func toFleetVM(entry limaListEntry) FleetVM {
	mode := "per-project"
	if entry.Name == SharedVMName {
		mode = "shared"
	}

	f := FleetVM{Name: entry.Name, Mode: mode}
	switch entry.Status {
	case "Running":
		f.State = string(stateRunning)
		f.CPUs = formatCPUs(entry.CPUs)
		f.Memory = humanizeBytes(entry.Memory)
		f.Disk = humanizeBytes(entry.Disk)
	case "Stopped":
		f.State = string(stateStopped)
		f.CPUs = formatCPUs(entry.Config.CPUs)
		f.Memory = entry.Config.Memory
		f.Disk = entry.Config.Disk
	default:
		f.State = string(stateUnexpected)
	}
	return f
}
