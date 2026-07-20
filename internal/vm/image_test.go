package vm

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
)

func testConfig(t *testing.T) config.Config {
	t.Helper()
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	cfg, err := config.New("bubble-testimg-0000000000000000")
	require.NoError(t, err)
	return cfg
}

// TestBuildImage_SuccessWritesMarkerAfterFullSequence proves buildImage
// writes the host-side marker only after the mkdir -> copy -> build
// sequence completes, in that call order (D-08, VM-04).
func TestBuildImage_SuccessWritesMarkerAfterFullSequence(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	var order []string
	var copiedFileContents []byte

	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "mkdir -p /tmp/bubble-agent"):
			order = append(order, "mkdir")
			return nil, nil
		case strings.Contains(joined, "id -u"):
			order = append(order, "discover-uid")
			return []byte("1001\n"), nil
		case strings.Contains(joined, "id -g"):
			order = append(order, "discover-gid")
			return []byte("1001\n"), nil
		default:
			order = append(order, "build")
			return nil, nil
		}
	}
	runCopy = func(src, dst string) ([]byte, error) {
		order = append(order, "copy")
		b, err := os.ReadFile(src)
		require.NoError(t, err)
		copiedFileContents = b
		return nil, nil
	}

	cfg := testConfig(t)

	err := buildImage("bubble-testimg-0000000000000000", cfg)
	require.NoError(t, err)

	require.Equal(t, []string{"mkdir", "copy", "build", "discover-uid", "discover-gid"}, order)
	require.Equal(t, bubbleAgentDockerfile, copiedFileContents, "staged file must be byte-identical to the embedded Dockerfile")

	_, statErr := os.Stat(cfg.ImageBuiltMarkerPath())
	require.NoError(t, statErr, "marker file must exist after a successful build")

	cacheContents, readErr := os.ReadFile(cfg.RunUserIDsCachePath())
	require.NoError(t, readErr, "run-user-ids cache file must exist after a successful build")
	require.Equal(t, "1001:1001\n", string(cacheContents))

	markerContents, markerReadErr := os.ReadFile(cfg.ImageBuiltMarkerPath())
	require.NoError(t, markerReadErr)
	require.Equal(t, imageMarkerVersion, strings.SplitN(string(markerContents), "\n", 2)[0])
}

// TestBuildImage_MkdirFailureNeverWritesMarker proves a mkdir failure
// surfaces the expected error and never creates the marker file.
func TestBuildImage_MkdirFailureNeverWritesMarker(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return nil, errors.New("mkdir boom")
	}
	runCopy = func(src, dst string) ([]byte, error) {
		t.Fatal("runCopy must not be called when mkdir fails")
		return nil, nil
	}

	cfg := testConfig(t)
	err := buildImage("bubble-testimg-0000000000000000", cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to prepare build context")

	_, statErr := os.Stat(cfg.ImageBuiltMarkerPath())
	require.True(t, os.IsNotExist(statErr))
}

// TestBuildImage_CopyFailureNeverWritesMarker proves a runCopy failure
// surfaces the expected error and never creates the marker file.
func TestBuildImage_CopyFailureNeverWritesMarker(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	buildCalled := false
	runShellExec = func(name string, args ...string) ([]byte, error) {
		if len(args) > 1 && args[1] == "nerdctl" {
			buildCalled = true
		}
		return nil, nil
	}
	runCopy = func(src, dst string) ([]byte, error) {
		return nil, errors.New("copy boom")
	}

	cfg := testConfig(t)
	err := buildImage("bubble-testimg-0000000000000000", cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to copy Dockerfile")
	require.False(t, buildCalled, "nerdctl build must never run after a copy failure")

	_, statErr := os.Stat(cfg.ImageBuiltMarkerPath())
	require.True(t, os.IsNotExist(statErr))
}

// TestBuildImage_BuildFailureNeverWritesMarker proves a nerdctl build
// failure surfaces the expected error and never creates the marker file.
func TestBuildImage_BuildFailureNeverWritesMarker(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	runShellExec = func(name string, args ...string) ([]byte, error) {
		if len(args) > 1 && args[1] == "nerdctl" {
			return nil, errors.New("build boom")
		}
		return nil, nil
	}
	runCopy = func(src, dst string) ([]byte, error) {
		return nil, nil
	}

	cfg := testConfig(t)
	err := buildImage("bubble-testimg-0000000000000000", cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to build bubble-agent image")

	_, statErr := os.Stat(cfg.ImageBuiltMarkerPath())
	require.True(t, os.IsNotExist(statErr))
}

// TestBuildImage_UIDDiscoveryFailureNeverWritesMarkerOrCache proves a
// failure discovering the sandbox user's UID surfaces the expected error
// and leaves neither the cache file nor the marker file written (D-02).
func TestBuildImage_UIDDiscoveryFailureNeverWritesMarkerOrCache(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg := testConfig(t)

	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "mkdir -p /tmp/bubble-agent") {
			return nil, nil
		}
		if strings.HasSuffix(joined, "id -u "+cfg.ContainerdUser) {
			return nil, errors.New("uid discovery boom")
		}
		return nil, nil
	}
	runCopy = func(src, dst string) ([]byte, error) {
		return nil, nil
	}

	err := buildImage("bubble-testimg-0000000000000000", cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to discover sandbox user UID")

	_, statErr := os.Stat(cfg.ImageBuiltMarkerPath())
	require.True(t, os.IsNotExist(statErr))
	_, cacheStatErr := os.Stat(cfg.RunUserIDsCachePath())
	require.True(t, os.IsNotExist(cacheStatErr))
}

// TestBuildImage_GIDDiscoveryFailureNeverWritesMarkerOrCache proves a
// failure discovering the sandbox user's GID surfaces the expected error
// and leaves neither the cache file nor the marker file written (D-02).
func TestBuildImage_GIDDiscoveryFailureNeverWritesMarkerOrCache(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg := testConfig(t)

	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "mkdir -p /tmp/bubble-agent") {
			return nil, nil
		}
		if strings.HasSuffix(joined, "id -g "+cfg.ContainerdUser) {
			return nil, errors.New("gid discovery boom")
		}
		return []byte("1001\n"), nil
	}
	runCopy = func(src, dst string) ([]byte, error) {
		return nil, nil
	}

	err := buildImage("bubble-testimg-0000000000000000", cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to discover sandbox user GID")

	_, statErr := os.Stat(cfg.ImageBuiltMarkerPath())
	require.True(t, os.IsNotExist(statErr))
	_, cacheStatErr := os.Stat(cfg.RunUserIDsCachePath())
	require.True(t, os.IsNotExist(cacheStatErr))
}

// TestReadRunUserIDs_MalformedContentReturnsError proves readRunUserIDs
// rejects content that doesn't contain exactly one ":" separator, never
// silently succeeding with an empty string.
func TestReadRunUserIDs_MalformedContentReturnsError(t *testing.T) {
	cfg := testConfig(t)
	require.NoError(t, os.MkdirAll(filepath.Dir(cfg.RunUserIDsCachePath()), 0o755))
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("not-valid-content\n"), 0o644))

	uid, gid, err := readRunUserIDs(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "bubble: error:")
	require.Empty(t, uid)
	require.Empty(t, gid)
}

// TestReadRunUserIDs_MissingFileReturnsError proves readRunUserIDs returns
// an explicit error, never a panic, when the cache file does not exist.
func TestReadRunUserIDs_MissingFileReturnsError(t *testing.T) {
	cfg := testConfig(t)

	uid, gid, err := readRunUserIDs(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "bubble: error:")
	require.Empty(t, uid)
	require.Empty(t, gid)
}

// TestImageMarkerIsCurrent_MissingReturnsFalseNoError proves the ordinary
// "not built yet" case (no marker file) is never treated as an error.
func TestImageMarkerIsCurrent_MissingReturnsFalseNoError(t *testing.T) {
	cfg := testConfig(t)

	current, err := imageMarkerIsCurrent(cfg)
	require.NoError(t, err)
	require.False(t, current)
}

// TestImageMarkerIsCurrent_OldFormatTimestampOnlyIsStale proves a pre-phase
// marker (bare RFC3339 timestamp, no version prefix) is correctly detected
// as stale rather than trusted (Pitfall 3).
func TestImageMarkerIsCurrent_OldFormatTimestampOnlyIsStale(t *testing.T) {
	cfg := testConfig(t)
	require.NoError(t, os.MkdirAll(filepath.Dir(cfg.ImageBuiltMarkerPath()), 0o755))
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte("2026-07-18T10:00:00Z\n"), 0o644))

	current, err := imageMarkerIsCurrent(cfg)
	require.NoError(t, err)
	require.False(t, current)
}

// TestImageMarkerIsCurrent_MatchingVersionIsCurrent proves a marker whose
// first line equals imageMarkerVersion is treated as current.
func TestImageMarkerIsCurrent_MatchingVersionIsCurrent(t *testing.T) {
	cfg := testConfig(t)
	require.NoError(t, os.MkdirAll(filepath.Dir(cfg.ImageBuiltMarkerPath()), 0o755))
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(imageMarkerVersion+"\nsome-timestamp\n"), 0o644))

	current, err := imageMarkerIsCurrent(cfg)
	require.NoError(t, err)
	require.True(t, current)
}

// TestImageMarkerIsCurrent_ReadErrorPropagates proves a genuine read error
// (not "not exist") is propagated rather than silently treated as "not
// current".
func TestImageMarkerIsCurrent_ReadErrorPropagates(t *testing.T) {
	cfg := testConfig(t)
	require.NoError(t, os.MkdirAll(cfg.ImageBuiltMarkerPath(), 0o755))

	_, err := imageMarkerIsCurrent(cfg)
	require.Error(t, err)
}

// TestBubbleAgentDockerfile_InstallsClaudeCodeCLI proves the embedded
// Dockerfile installs and build-time-verifies the Claude Code CLI (CONT-04).
func TestBubbleAgentDockerfile_InstallsClaudeCodeCLI(t *testing.T) {
	content := string(bubbleAgentDockerfile)
	require.Contains(t, content, "npm install -g @anthropic-ai/claude-code")
	require.Contains(t, content, "claude --version")
}

// TestBubbleAgentDockerfile_WorkdirIsUnderRunUserHome proves BUBBLE_DIR was
// relocated from /bubble to under $RUN_USER's home directory (D-09), and
// that the stale /workspace path is still corrected everywhere in the
// Dockerfile (D-08, RESEARCH.md Pitfall 7).
func TestBubbleAgentDockerfile_WorkdirIsUnderRunUserHome(t *testing.T) {
	content := string(bubbleAgentDockerfile)
	require.Contains(t, content, `BUBBLE_DIR="/home/$RUN_USER/bubble"`)
	require.False(t, strings.Contains(content, "/workspace"), "no remaining /workspace references should exist")
}

// TestBubbleAgentDockerfile_NoStrayRootPaths proves every remaining
// /root-rooted path was relocated under $RUN_USER's home directory (D-09,
// Pitfall 4) — no non-comment line in the Dockerfile references /root.
func TestBubbleAgentDockerfile_NoStrayRootPaths(t *testing.T) {
	content := string(bubbleAgentDockerfile)
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		require.NotContains(t, line, "/root")
	}
}

// TestBubbleAgentDockerfile_NeverBakesHostCredentials proves the Dockerfile
// contains no COPY/ADD instruction referencing .claude or .cursor — host
// credentials must only ever reach the container via 03-04's runtime
// bind-mounts, never baked into an image layer at build time (CONT-04).
func TestBubbleAgentDockerfile_NeverBakesHostCredentials(t *testing.T) {
	content := string(bubbleAgentDockerfile)
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "COPY") || strings.HasPrefix(trimmed, "ADD") {
			require.NotContains(t, trimmed, ".claude")
			require.NotContains(t, trimmed, ".cursor")
		}
	}
}
