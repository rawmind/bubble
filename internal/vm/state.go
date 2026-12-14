package vm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"bubble/internal/config"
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
		Mounts []struct {
			Location string `json:"location"`
			Writable bool   `json:"writable"`
		} `json:"mounts"`
	} `json:"config"`
}

var warnSink io.Writer = os.Stderr

func legacyOutputMount(entry limaListEntry, cfg config.Config) (string, bool) {
	legacy := map[string]bool{
		filepath.Clean(cfg.OutputDir()):                      true,
		filepath.Clean(filepath.Join(cfg.BaseDir, "output")): true,
	}
	for _, m := range entry.Config.Mounts {
		if m.Writable && legacy[filepath.Clean(m.Location)] {
			return m.Location, true
		}
	}
	return "", false
}

func WarnLegacyOutputMount(name string, cfg config.Config) {
	out, err := runList(name)
	if err != nil {
		slog.Debug("legacy output mount check skipped", "name", name, "err", err)
		return
	}
	var entry limaListEntry
	if err := json.NewDecoder(bytes.NewReader(out)).Decode(&entry); err != nil {
		slog.Debug("legacy output mount check skipped", "name", name, "err", err)
		return
	}
	location, found := legacyOutputMount(entry, cfg)
	if !found {
		return
	}
	if cfg.IsShared(name) {
		fmt.Fprintf(warnSink, "bubble: warning: the shared VM %s was created by an older bubble and still mounts %s writable. Nothing uses it any more, but it exposes that host directory to the VM. Recreating the VM drops it, but `bubble destroy --shared` deletes the shared VM together with every project's sandbox workspace and agent login in it: from each project bound to it, first land or save its work with `bubble export --apply` or `bubble export -o <file>`, then run `bubble destroy --shared` and `bubble shell --shared`.\n", name, location)
		return
	}
	fmt.Fprintf(warnSink, "bubble: warning: VM %s was created by an older bubble and still mounts %s writable. Nothing uses it any more, but it exposes that host directory to the VM. Recreating the VM drops it, but `bubble destroy` deletes the sandbox workspace, the default patch file and the agent login in the VM: first land or save the work with `bubble export --apply` or `bubble export -o <file>` (a path outside %s), then run `bubble destroy` and `bubble shell`.\n", name, location, cfg.OutputDir())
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
