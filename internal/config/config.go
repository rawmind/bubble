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

// Config holds the resolved path layout for a single project's sandbox.
type Config struct {
	// Name is the sandbox's VM name, expected to be the already-sanitized
	// output of internal/naming.Name().
	Name string
	// BaseDir is bubble's global config directory (~/.config/bubble).
	BaseDir string
	// SandboxDir is this sandbox's per-project directory
	// (~/.config/bubble/sandboxes/<name>).
	SandboxDir string
}

// BaseDir returns bubble's global config directory, ~/.config/bubble,
// resolved against the current user's home directory. It performs no I/O
// — the directory is not created as a side effect of calling this
// function.
func BaseDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("bubble: error: could not resolve home directory: %w", err)
	}
	return filepath.Join(home, ".config", "bubble"), nil
}

// New computes the Config for the sandbox identified by name (expected to
// be internal/naming.Name()'s output). It performs no I/O — no file or
// directory is created as a side effect of calling New.
//
// As defense in depth against a path-traversal name reaching SandboxDir
// (even though callers are expected to pass naming.Name()'s already-
// sanitized output), name must not contain a path separator or a ".."
// segment.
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
	}, nil
}

// ImageBuiltMarkerPath returns the host-side marker file path bubble writes
// after the bubble-agent image has been built successfully for this
// sandbox (D-08, VM-04). It performs no I/O — the file is not created or
// checked for existence as a side effect of calling this method.
func (c Config) ImageBuiltMarkerPath() string {
	return filepath.Join(c.SandboxDir, "image-built")
}
