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

type Config struct {
	Name string
	BaseDir string
	SandboxDir string
	Debug bool
	ContainerdUser string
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
		ContainerdUser: "wanderer",
	}, nil
}

// ImageBuiltMarkerPath returns the host-side marker file path bubble writes
// after the bubble-agent image has been built successfully for this
// sandbox (D-08, VM-04). It performs no I/O — the file is not created or
// checked for existence as a side effect of calling this method.
func (c Config) ImageBuiltMarkerPath() string {
	return filepath.Join(c.SandboxDir, "image-built")
}

// RunUserIDsCachePath returns the host-side path where buildImage caches
// the ContainerdUser's discovered numeric UID/GID pair, discovered by
// actually running the built bubble-agent image rather than assumed
// (D-02). It lives alongside the image-built marker under SandboxDir. It
// performs no I/O — the file is not created or checked for existence as a
// side effect of calling this method.
func (c Config) RunUserIDsCachePath() string {
	return filepath.Join(c.SandboxDir, "run-user-ids")
}

// OutputDir returns the host-side directory `bubble export` writes its
// patch file into for this sandbox. It performs no I/O — callers are
// responsible for creating it (e.g. via os.MkdirAll) before relying on its
// existence. The returned path is fixed and deterministic for a given
// Config — repeated calls always return the same value.
func (c Config) OutputDir() string {
	return filepath.Join(c.BaseDir, "output", c.Name)
}

// PatchFilePath returns the host-side path `bubble export` writes its patch
// file to — a fixed, always-overwritten path, never timestamped or
// versioned. It performs no I/O — callers are responsible for creating the
// containing directory (see OutputDir) before writing to it.
func (c Config) PatchFilePath() string {
	return filepath.Join(c.OutputDir(), "changes.patch")
}
