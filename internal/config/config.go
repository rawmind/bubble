package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"bubble/internal/preset"
)

const VMWorkspaceDir = "workspace"
const DefaultContainerdUser = "wanderer"

type Config struct {
	Name           string
	BaseDir        string
	SandboxDir     string
	ContainerdUser string
	DockerfilePath string
	// Presets is the resolved --preset selection, in selection order. Nil is
	// the bare default: no tool mounts, no installs (D-10).
	Presets []preset.Preset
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
		Name:           name,
		BaseDir:        base,
		SandboxDir:     filepath.Join(base, "sandboxes", name),
		ContainerdUser: DefaultContainerdUser,
	}, nil
}

func (c Config) ImageBuiltMarkerPath() string {
	return filepath.Join(c.SandboxDir, "image-built")
}

func (c Config) RunUserIDsCachePath() string {
	return filepath.Join(c.SandboxDir, "run-user-ids")
}

func (c Config) LogFilePath() string {
	return filepath.Join(c.SandboxDir, "bubble.log")
}

func (c Config) SetupLogPath() string {
	return filepath.Join(c.SandboxDir, "setup.log")
}

func (c Config) BuildLogPath() string {
	return filepath.Join(c.SandboxDir, "build.log")
}

func (c Config) ComposeLogPath() string {
	return filepath.Join(c.SandboxDir, "compose.log")
}

func (c Config) BindingFilePath() string {
	return filepath.Join(c.SandboxDir, "binding.json")
}

// Host-side sentinel gating the one-time notice that this project's agent
// credentials in the shared VM moved to a per-project location (D-21). Kept on
// the host so the notice needs no VM round-trip and no VM-side state, matching
// how every other artifact path here is derived from SandboxDir.
func (c Config) SharedCredentialsMarkerPath() string {
	return filepath.Join(c.SandboxDir, "shared-credentials-namespaced")
}

func (c Config) OutputDir() string {
	return filepath.Join(c.BaseDir, "output", c.Name)
}

func (c Config) PatchFilePath() string {
	return filepath.Join(c.OutputDir(), "changes.patch")
}
