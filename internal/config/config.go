// Package config defines bubble's on-disk path layout as pure functions.
// This package performs no filesystem I/O (no file/directory creation) —
// it only computes where things live. Read/write persistence (Load/Save)
// is deliberately out of scope for this phase (D-04) and is added by a
// later phase once something actually needs to be persisted.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// VMWorkspaceDir is the single path component naming bubble's rsync
// destination inside the VM guest — it is a VM-GUEST-side path component
// (D-03), not a host filesystem path, and it is never combined with a host
// directory via filepath.Join. Callers resolve the VM's own login user's
// home directory at runtime (e.g. by running `sh -c "echo $HOME"` inside
// the guest, per RESEARCH.md's guest-vs-host home-directory distinction)
// and concatenate this constant onto that resolved guest path with a plain
// "/" separator. This directory is disposable and reserved for bubble's
// rsync destination only — never /var/lib/bubble, which is reserved for
// bubble's own sentinel/state files (Phase 2 convention).
const VMWorkspaceDir = "workspace"

// VMClaudeAuthFile is the single path component naming the guest-side copy
// of the host's ~/.claude.json — the file (not a directory) that carries
// Claude Code's OAuth/account state (G-03-17). It follows the same
// VM-GUEST-side convention as VMWorkspaceDir: it is resolved against the
// VM's own login user's home directory at runtime (never combined with a
// host filesystem path via filepath.Join). Claude Code's OAuth/account
// state lives in ~/.claude.json, a FILE that sits directly under $HOME as
// a sibling of ~/.claude/ — never inside it — so the existing ~/.claude
// directory mount never reaches it. Lima's own mounts: block only accepts
// directory locations (its validation rejects any non-directory
// mounts[].location outright), so this file cannot be live-mounted the
// same way ~/.claude and ~/.cursor are; internal/vm/shell.go's
// syncClaudeAuthFile instead copies it into this guest-side path via
// `limactl copy` fresh before every `bubble shell` invocation.
const VMClaudeAuthFile = "bubble-claude-auth.json"

type Config struct {
	Name string
	BaseDir string
	SandboxDir string
	Debug bool
}

func BaseDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("bubble: error: could not resolve home directory: %w", err)
	}
	return filepath.Join(home, ".config", "bubble"), nil
}

func New(name string) (Config, error) {
	if strings.ContainsRune(name, filepath.Separator) || strings.Contains(name, "..") {
		return Config{}, fmt.Errorf("bubble: error: invalid sandbox name %q", name)
	}

	base, err := BaseDir()
	if err != nil {
		return Config{}, err
	}

	return Config{
		Name:       name,
		BaseDir:    base,
		SandboxDir: filepath.Join(base, "sandboxes", name),
		Debug:      os.Getenv("BUBBLE_DEBUG") != "",
	}, nil
}

// ImageBuiltMarkerPath returns the host-side marker file path bubble writes
// after the bubble-agent image has been built successfully for this
// sandbox (D-08, VM-04). It performs no I/O — the file is not created or
// checked for existence as a side effect of calling this method.
func (c Config) ImageBuiltMarkerPath() string {
	return filepath.Join(c.SandboxDir, "image-built")
}
