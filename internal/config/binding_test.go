package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func newTempConfig(t *testing.T) Config {
	t.Helper()
	dir := t.TempDir()
	return Config{
		Name:       "bubble-myproj-abc123",
		BaseDir:    dir,
		SandboxDir: filepath.Join(dir, "sandboxes", "bubble-myproj-abc123"),
	}
}

func TestBindingRoundTrip(t *testing.T) {
	cfg := newTempConfig(t)

	want := Binding{VM: "bubble-shared", Mode: BindingModeShared}
	require.NoError(t, WriteBinding(cfg, want))

	got, ok, err := ReadBinding(cfg)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, want, got)
}

func TestBindingAbsentDefaultsPerProject(t *testing.T) {
	cfg := newTempConfig(t)

	got, ok, err := ReadBinding(cfg)
	require.NoError(t, err)
	require.False(t, ok)
	require.Equal(t, Binding{}, got)
}

func TestBindingFilePath(t *testing.T) {
	cfg := newTempConfig(t)

	require.Equal(t, filepath.Join(cfg.SandboxDir, "binding.json"), cfg.BindingFilePath())
}

func TestWriteBindingCreatesSandboxDir(t *testing.T) {
	cfg := newTempConfig(t)

	_, statErr := os.Stat(cfg.SandboxDir)
	require.True(t, os.IsNotExist(statErr), "precondition: SandboxDir must not exist yet")

	require.NoError(t, WriteBinding(cfg, Binding{VM: "bubble-shared", Mode: BindingModeShared}))

	_, statErr = os.Stat(cfg.BindingFilePath())
	require.NoError(t, statErr, "binding.json must exist after WriteBinding")
}
