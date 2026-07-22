package logging

import (
	"bytes"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func resetTee(t *testing.T, stderr io.Writer) {
	t.Helper()
	tee.mu.Lock()
	tee.stderr = stderr
	tee.file = nil
	tee.mute = false
	tee.mu.Unlock()
	fh = nil
}

func TestParseLevel(t *testing.T) {
	tests := []struct {
		name      string
		raw       string
		wantLevel slog.Level
		wantWarn  bool
	}{
		{"unset", "", slog.LevelWarn, false},
		{"debug", "debug", slog.LevelDebug, false},
		{"DEBUG", "DEBUG", slog.LevelDebug, false},
		{"Debug", "Debug", slog.LevelDebug, false},
		{"info trimmed", " info ", slog.LevelInfo, false},
		{"warn", "warn", slog.LevelWarn, false},
		{"error", "error", slog.LevelError, false},
		{"trace invalid", "trace", slog.LevelWarn, true},
		{"verbose invalid", "verbose", slog.LevelWarn, true},
		{"numeric invalid", "3", slog.LevelWarn, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			lvl, warn := parseLevel(tc.raw)
			require.Equal(t, tc.wantLevel, lvl)
			if tc.wantWarn {
				require.NotEmpty(t, warn)
				require.Contains(t, warn, "unknown")
				require.Contains(t, warn, "BUBBLE_LOG_LEVEL")
				require.Contains(t, warn, "warn")
				require.Contains(t, warn, strings.TrimSpace(tc.raw))
			} else {
				require.Empty(t, warn)
			}
		})
	}
}

func TestLevelFiltering(t *testing.T) {
	var buf bytes.Buffer
	resetTee(t, &buf)

	t.Setenv("BUBBLE_LOG_LEVEL", "warn")
	Init()
	resetTee(t, &buf)
	slog.Debug("suppressed at warn")
	require.Empty(t, buf.String())

	buf.Reset()
	t.Setenv("BUBBLE_LOG_LEVEL", "debug")
	Init()
	resetTee(t, &buf)
	slog.Debug("emitted at debug")
	require.Contains(t, buf.String(), "emitted at debug")
}

func TestTeeToFile(t *testing.T) {
	var buf bytes.Buffer
	resetTee(t, &buf)

	t.Setenv("BUBBLE_LOG_LEVEL", "info")
	Init()
	resetTee(t, &buf)

	path := filepath.Join(t.TempDir(), "sandbox", "bubble.log")
	require.NoError(t, AttachFile(path))
	t.Cleanup(func() { _ = Close() })

	slog.Info("tee record", "key", "value")

	require.Contains(t, buf.String(), "tee record")

	fileBytes, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(fileBytes), "tee record")
}

func TestAttachFilePermsTruncate(t *testing.T) {
	var buf bytes.Buffer
	resetTee(t, &buf)

	t.Setenv("BUBBLE_LOG_LEVEL", "info")
	Init()
	resetTee(t, &buf)

	dir := filepath.Join(t.TempDir(), "sandbox")
	path := filepath.Join(dir, "bubble.log")

	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(path, []byte("STALE PRIOR CONTENT\n"), 0o644))

	require.NoError(t, AttachFile(path))
	t.Cleanup(func() { _ = Close() })

	dirInfo, err := os.Stat(dir)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), dirInfo.Mode().Perm())

	fileInfo, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), fileInfo.Mode().Perm())

	slog.Info("post attach record")

	fileBytes, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NotContains(t, string(fileBytes), "STALE PRIOR CONTENT")
	require.Contains(t, string(fileBytes), "post attach record")
}

func TestAttachFileCreatesDirWith0700(t *testing.T) {
	var buf bytes.Buffer
	resetTee(t, &buf)

	t.Setenv("BUBBLE_LOG_LEVEL", "info")
	Init()
	resetTee(t, &buf)

	dir := filepath.Join(t.TempDir(), "fresh", "sandbox")
	path := filepath.Join(dir, "bubble.log")

	require.NoError(t, AttachFile(path))
	t.Cleanup(func() { _ = Close() })

	dirInfo, err := os.Stat(dir)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), dirInfo.Mode().Perm())
}

func TestMuteStderr(t *testing.T) {
	var buf bytes.Buffer
	resetTee(t, &buf)

	t.Setenv("BUBBLE_LOG_LEVEL", "info")
	Init()
	resetTee(t, &buf)

	path := filepath.Join(t.TempDir(), "sandbox", "bubble.log")
	require.NoError(t, AttachFile(path))
	t.Cleanup(func() { _ = Close() })

	MuteStderr()
	slog.Info("muted line")
	require.NotContains(t, buf.String(), "muted line")

	fileBytes, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(fileBytes), "muted line")

	UnmuteStderr()
	slog.Info("unmuted line")
	require.Contains(t, buf.String(), "unmuted line")
}

func TestNoSecretsInLog(t *testing.T) {
	var buf bytes.Buffer
	resetTee(t, &buf)

	t.Setenv("BUBBLE_LOG_LEVEL", "debug")
	Init()
	resetTee(t, &buf)

	path := filepath.Join(t.TempDir(), "sandbox", "bubble.log")
	require.NoError(t, AttachFile(path))
	t.Cleanup(func() { _ = Close() })

	slog.Debug("exec",
		"argv", []string{"limactl", "shell", "bubble", "nerdctl", "run", "-v", "/home/user/.claude:/home/user/.claude"},
		"projectDir", "/Users/dev/project",
		"workspaceDest", "/home/wanderer/workspace",
	)

	fileBytes, err := os.ReadFile(path)
	require.NoError(t, err)
	content := string(fileBytes)

	require.NotContains(t, content, "sk-ant-")
	require.NotContains(t, content, "access_token")
	require.NotContains(t, content, "refresh_token")
	require.NotContains(t, content, "Bearer ")
	require.Contains(t, content, "/home/user/.claude")
}
