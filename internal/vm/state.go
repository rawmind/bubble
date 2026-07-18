// Package vm drives the lifecycle of a project's Lima VM sandbox —
// detecting whether it exists, is stopped, or is running, and (in later
// plans) creating/starting it. Every subprocess call follows
// internal/preflight's overridable-package-level-var pattern so this
// package is fully unit-testable without invoking the real limactl binary.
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

// instanceState is the result of detectState — a targeted classification
// of a single named Lima instance (D-11). It is never inferred/guessed:
// any status literal that is not exactly "Running" or "Stopped" is
// classified as stateUnexpected rather than silently coerced into a known
// state.
type instanceState string

const (
	stateNonexistent instanceState = "nonexistent"
	stateStopped     instanceState = "stopped"
	stateRunning     instanceState = "running"
	stateUnexpected  instanceState = "unexpected"
)

// limaListEntry is the shape of a single JSON object emitted by
// `limactl list <name> --json` for an existing instance. Only the fields
// bubble currently needs are decoded.
type limaListEntry struct {
	Name   string `json:"name"`
	Status string `json:"status"` // observed values: "Running", "Stopped"
}

// runList is an overridable package-level var (matching
// internal/preflight's lookPath/runVersion pattern) so detectState can be
// tested hermetically without depending on a real limactl installation or
// any real Lima VM state.
var runList = func(name string) ([]byte, error) {
	return exec.Command("limactl", "list", name, "--json").Output()
}

// detectState queries the state of the named Lima instance via a targeted
// `limactl list <name> --json` call (not the full instance list) and
// classifies it as nonexistent, stopped, running, or unexpected (D-11).
//
// "Not found" is signaled by limactl via a non-zero exit code and a
// distinctive stderr substring (see the exit-code branch below) — not by
// any JSON field — so that case is checked first, before any attempt to
// decode stdout as JSON. Every other subprocess failure is routed through
// subprocess.WrapExitError.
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
