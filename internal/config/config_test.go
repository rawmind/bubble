package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBaseDir_ResolvesUnderHOME(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)

	base, err := BaseDir()
	require.NoError(t, err)
	require.Equal(t, filepath.Join(tmpHome, ".config", "bubble"), base)
}

func TestNew_PopulatesSandboxDirAndFields(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)

	name := "bubble-myproj-abc123"
	cfg, err := New(name)
	require.NoError(t, err)

	expectedBase, err := BaseDir()
	require.NoError(t, err)

	require.Equal(t, name, cfg.Name)
	require.Equal(t, expectedBase, cfg.BaseDir)
	require.Equal(t, filepath.Join(expectedBase, "sandboxes", name), cfg.SandboxDir)
}

func TestNew_NoIOSideEffects(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)

	cfg, err := New("bubble-myproj-abc123")
	require.NoError(t, err)

	_, statErr := os.Stat(cfg.SandboxDir)
	require.Error(t, statErr)
	require.True(t, os.IsNotExist(statErr), "New must not create SandboxDir as a side effect")
}

func TestLogPaths(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)

	cfg, err := New("bubble-myproj-abc123")
	require.NoError(t, err)

	require.Equal(t, filepath.Join(cfg.SandboxDir, "setup.log"), cfg.SetupLogPath())
	require.Equal(t, filepath.Join(cfg.SandboxDir, "build.log"), cfg.BuildLogPath())
}

func TestConfig_ImageBuiltMarkerPath(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)

	cfg, err := New("bubble-myproj-abc123")
	require.NoError(t, err)

	require.Equal(t, filepath.Join(cfg.SandboxDir, "image-built"), cfg.ImageBuiltMarkerPath())

	_, statErr := os.Stat(cfg.ImageBuiltMarkerPath())
	require.Error(t, statErr)
	require.True(t, os.IsNotExist(statErr), "ImageBuiltMarkerPath must not create the marker file as a side effect")
}

func TestConfig_RunUserIDsCachePath(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)

	cfg, err := New("bubble-myproj-abc123")
	require.NoError(t, err)

	require.Equal(t, filepath.Join(cfg.SandboxDir, "run-user-ids"), cfg.RunUserIDsCachePath())

	_, statErr := os.Stat(cfg.RunUserIDsCachePath())
	require.Error(t, statErr)
	require.True(t, os.IsNotExist(statErr), "RunUserIDsCachePath must not create the cache file as a side effect")
}

func TestConfig_LogFilePath(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)

	cfg, err := New("bubble-myproj-abc123")
	require.NoError(t, err)

	require.Equal(t, filepath.Join(cfg.SandboxDir, "bubble.log"), cfg.LogFilePath())

	_, statErr := os.Stat(cfg.LogFilePath())
	require.Error(t, statErr)
	require.True(t, os.IsNotExist(statErr), "LogFilePath must not create the log file as a side effect")
}

func TestConfig_OutputDir(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)

	cfg, err := New("bubble-myproj-abc123")
	require.NoError(t, err)

	require.Equal(t, filepath.Join(cfg.BaseDir, "output", cfg.Name), cfg.OutputDir())

	_, statErr := os.Stat(cfg.OutputDir())
	require.Error(t, statErr)
	require.True(t, os.IsNotExist(statErr), "OutputDir must not create the directory as a side effect")
}

func TestConfig_PatchFilePath(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)

	cfg, err := New("bubble-myproj-abc123")
	require.NoError(t, err)

	require.Equal(t, filepath.Join(cfg.OutputDir(), "changes.patch"), cfg.PatchFilePath())

	_, statErr := os.Stat(cfg.PatchFilePath())
	require.Error(t, statErr)
	require.True(t, os.IsNotExist(statErr), "PatchFilePath must not create the file as a side effect")
}

func TestVMWorkspaceDir_IsNonEmptyLiteral(t *testing.T) {
	require.NotEqual(t, "", VMWorkspaceDir)
	require.False(t, strings.Contains(VMWorkspaceDir, "/"), "VMWorkspaceDir must be a single path component, never a multi-segment path")
}

func TestNew_RejectsPathTraversalNames(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)

	tests := []string{"../escape", "a/b"}

	for _, name := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := New(name)
			require.Error(t, err, "expected New(%q) to reject a name containing a separator or \"..\"", name)
		})
	}
}

func TestPresetVMPathFor(t *testing.T) {
	cfg := Config{Name: "bubble-proj-1111111111111111", ContainerdUser: "wanderer"}

	t.Run("per-project is unchanged from the pre-namespacing form", func(t *testing.T) {
		require.False(t, cfg.IsShared(cfg.Name))
		require.Equal(t, "/home/wanderer/.claude", cfg.PresetPath(cfg.Name, ".claude"))
		require.Equal(t, "/home/wanderer/.config/cursor", cfg.PresetPath(cfg.Name, ".config/cursor"))
	})

	t.Run("shared is namespaced by project", func(t *testing.T) {
		require.True(t, cfg.IsShared(SharedVMName))
		require.Equal(t,
			"/home/wanderer/credentials/bubble-proj-1111111111111111/.claude",
			cfg.PresetPath(SharedVMName, ".claude"))
	})

	t.Run("two projects in the shared VM get distinct paths", func(t *testing.T) {
		other := Config{Name: "bubble-other-2222222222222222", ContainerdUser: "wanderer"}
		a := cfg.PresetPath(SharedVMName, ".claude")
		b := other.PresetPath(SharedVMName, ".claude")
		require.NotEqual(t, a, b)
		require.False(t, strings.HasPrefix(a, b), "neither project's path may contain the other's")
		require.False(t, strings.HasPrefix(b, a))
	})

	t.Run("the run user is honoured", func(t *testing.T) {
		other := Config{Name: cfg.Name, ContainerdUser: "someone"}
		require.Equal(t, "/home/someone/.claude", other.PresetPath(other.Name, ".claude"))
	})
}
