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

func TestVMWorkspaceDir_IsNonEmptyLiteral(t *testing.T) {
	require.NotEqual(t, "", VMWorkspaceDir)
	require.False(t, strings.Contains(VMWorkspaceDir, "/"), "VMWorkspaceDir must be a single path component, never a multi-segment path")
}

func TestVMClaudeAuthFile_IsNonEmptyLiteralDistinctFromWorkspaceDir(t *testing.T) {
	require.NotEqual(t, "", VMClaudeAuthFile)
	require.False(t, strings.Contains(VMClaudeAuthFile, "/"), "VMClaudeAuthFile must be a single path component, never a multi-segment path")
	require.NotEqual(t, VMWorkspaceDir, VMClaudeAuthFile)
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
