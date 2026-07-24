package cli

import (
	"bytes"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
)

func TestPrintLogs_BuildLog(t *testing.T) {
	t.Run("surfaces build.log alongside setup.log when present", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		cfg, err := config.New("bubble-testlog-0000000000000000")
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(cfg.SandboxDir, 0o700))
		require.NoError(t, os.WriteFile(cfg.SetupLogPath(), []byte("setup transcript body\n"), 0o600))
		require.NoError(t, os.WriteFile(cfg.BuildLogPath(), []byte("build transcript body\n"), 0o600))

		var out bytes.Buffer
		printLogs(&out, cfg, "bubble-testlog-0000000000000000", "stopped")

		got := out.String()
		require.Contains(t, got, cfg.BuildLogPath(), "build.log path header must appear")
		require.Contains(t, got, "build transcript body", "build.log content must be printed")
		require.Contains(t, got, cfg.SetupLogPath(), "setup.log path header must still appear")
		require.Contains(t, got, "setup transcript body", "setup.log content must still be printed")
	})

	t.Run("silently skips build.log when absent", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		cfg, err := config.New("bubble-testlog-1111111111111111")
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(cfg.SandboxDir, 0o700))
		require.NoError(t, os.WriteFile(cfg.SetupLogPath(), []byte("setup only\n"), 0o600))

		var out bytes.Buffer
		printLogs(&out, cfg, "bubble-testlog-1111111111111111", "stopped")

		got := out.String()
		require.NotContains(t, got, cfg.BuildLogPath(), "absent build.log must produce no header")
		require.Contains(t, got, cfg.SetupLogPath(), "setup.log must still be surfaced")
	})
}
