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
const SharedVMName = "bubble-shared"

type Config struct {
	Name           string
	BaseDir        string
	SandboxDir     string
	ContainerdUser string
	DockerfilePath string
	Presets        []preset.Preset
	MainRepo       string
	AddedRepos     []Repo
	RepoAs         string
	RepoAdds       []RepoAdd
	LimitSites     bool
	AllowedSites   []string
	SiteProxy      string
	SandboxMAC     string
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

func (c Config) SharedCredentialsMarkerPath() string {
	return filepath.Join(c.SandboxDir, "shared-credentials-namespaced")
}

func (c Config) OutputDir() string {
	return filepath.Join(c.BaseDir, "output", c.Name)
}

func (c Config) PatchFilePath() string {
	return filepath.Join(c.OutputDir(), "changes.patch")
}

func (c Config) RepoPatchFilePath(name string) string {
	return filepath.Join(c.OutputDir(), PatchFileName(name))
}

func (c Config) WritableRepos() []string {
	names := []string{c.MainRepo}
	for _, repo := range c.AddedRepos {
		if repo.Writable {
			names = append(names, repo.Name)
		}
	}
	return names
}

func (c Config) IsShared(vmName string) bool {
	return c.Name != vmName
}

func (c Config) PresetPath(vmName string, rel string) string {
	if c.IsShared(vmName) {
		return "/home/" + c.ContainerdUser + "/credentials/" + c.Name + "/" + rel
	}
	return "/home/" + c.ContainerdUser + "/" + rel
}
