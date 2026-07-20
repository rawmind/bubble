package vm

import (
	"errors"
	"os"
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
		if strings.Contains(joined, "mkdir -p /tmp/bubble-agent") {
			order = append(order, "mkdir")
		} else {
			order = append(order, "build")
		}
		return nil, nil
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

	require.Equal(t, []string{"mkdir", "copy", "build"}, order)
	require.Equal(t, bubbleAgentDockerfile, copiedFileContents, "staged file must be byte-identical to the embedded Dockerfile")

	_, statErr := os.Stat(cfg.ImageBuiltMarkerPath())
	require.NoError(t, statErr, "marker file must exist after a successful build")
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
