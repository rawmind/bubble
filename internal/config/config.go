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
