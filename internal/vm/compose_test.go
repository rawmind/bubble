package vm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func composeFakeExec(t *testing.T, order *[]string, capturedComposeArgs *[]string, upOut []byte, upErr error) func(string, ...string) ([]byte, error) {
	t.Helper()
	return func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "image inspect"):
			*order = append(*order, "image")
			return []byte("[{}]"), nil
		case strings.Contains(joined, "network inspect"):
			*order = append(*order, "net")
			return []byte("[{}]"), nil
		case strings.Contains(joined, "sudo cat"):
			return []byte(patchedConflist), nil
		case len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME":
			return []byte("/home/testuser\n"), nil
		case len(args) >= 2 && args[0] == "mkdir" && args[1] == "-p":
			return []byte(""), nil
		case len(args) >= 2 && args[0] == "sudo" && args[1] == "rsync":
			*order = append(*order, "sync")
			return []byte(""), nil
		case len(args) >= 2 && args[0] == "sudo" && args[1] == "chown":
			return []byte(""), nil
		case strings.Contains(joined, "compose") && strings.Contains(joined, "up"):
			*order = append(*order, "compose")
			*capturedComposeArgs = args
			return upOut, upErr
		default:
			t.Fatalf("unexpected runShellExec args: %v", args)
			return nil, nil
		}
	}
}

func TestComposeUp_CallOrderImageSyncNetworkCompose(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
	projectDir := t.TempDir()

	var order []string
	var composeArgs []string
	runShellExec = composeFakeExec(t, &order, &composeArgs, []byte("Creating container foo\n"), nil)
	runCopy = func(src, dst string) ([]byte, error) { return nil, nil }

	err := ComposeUp(cfg.Name, cfg, projectDir, "compose.yaml", false)
	require.NoError(t, err)

	require.Equal(t, []string{"image", "sync", "net", "compose"}, order,
		"ensureShellImage must precede SyncWorkspace must precede EnsureNetwork must precede compose up (Pitfall 2 + D-08)")
}

func TestComposeUp_ComposeArgvPinsProjectAndFile(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
	projectDir := t.TempDir()

	var order []string
	var composeArgs []string
	runShellExec = composeFakeExec(t, &order, &composeArgs, []byte(""), nil)
	runCopy = func(src, dst string) ([]byte, error) { return nil, nil }

	require.NoError(t, ComposeUp(cfg.Name, cfg, projectDir, "compose.yaml", false))

	expected := []string{
		"sudo", "nerdctl", "compose",
		"-p", composeProjectNameFor(cfg.Name),
		"-f", "/home/testuser/workspace/compose.yaml",
		"--project-directory", "/home/testuser/workspace",
		"up", "-d",
	}
	require.Equal(t, expected, composeArgs,
		"-p must be composeProjectNameFor(cfg.Name), never a bare directory basename (D-11)")
}

func TestComposeUp_NoSyncSkipsWorkspaceRsync(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
	projectDir := t.TempDir()

	var order []string
	var composeArgs []string
	runShellExec = composeFakeExec(t, &order, &composeArgs, []byte(""), nil)
	runCopy = func(src, dst string) ([]byte, error) { return nil, nil }

	require.NoError(t, ComposeUp(cfg.Name, cfg, projectDir, "compose.yaml", true))
	require.NotContains(t, order, "sync", "--no-sync must skip the workspace rsync")
}

func TestComposeUp_WritesComposeLogOnSuccess(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
	projectDir := t.TempDir()

	transcript := []byte("Creating container foo\nStarted foo\n")
	var order []string
	var composeArgs []string
	runShellExec = composeFakeExec(t, &order, &composeArgs, transcript, nil)
	runCopy = func(src, dst string) ([]byte, error) { return nil, nil }

	require.NoError(t, ComposeUp(cfg.Name, cfg, projectDir, "compose.yaml", false))

	logged, err := os.ReadFile(cfg.ComposeLogPath())
	require.NoError(t, err)
	require.Equal(t, transcript, logged, "the up transcript must be truncate-written to compose.log verbatim")
}

func TestComposeUp_FailureNamesComposeLogPath(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
	projectDir := t.TempDir()

	var order []string
	var composeArgs []string
	runShellExec = composeFakeExec(t, &order, &composeArgs, []byte("boom"), fakeExitError(1))
	runCopy = func(src, dst string) ([]byte, error) { return nil, nil }

	err := ComposeUp(cfg.Name, cfg, projectDir, "compose.yaml", false)
	require.Error(t, err)
	require.Contains(t, err.Error(), cfg.ComposeLogPath(), "an up failure must name the compose.log path")
}

func TestResolveComposeFile_MinimalPickAndExplicit(t *testing.T) {
	t.Run("picks the first existing candidate", func(t *testing.T) {
		cwd := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(cwd, "docker-compose.yml"), []byte("services: {}\n"), 0o644))

		got, err := resolveComposeFile(cwd, "")
		require.NoError(t, err)
		require.Equal(t, filepath.Join(cwd, "docker-compose.yml"), got)
	})

	t.Run("explicit -f is validated and returned", func(t *testing.T) {
		cwd := t.TempDir()
		explicit := filepath.Join(cwd, "custom.yml")
		require.NoError(t, os.WriteFile(explicit, []byte("services: {}\n"), 0o644))

		got, err := resolveComposeFile(cwd, "custom.yml")
		require.NoError(t, err)
		require.Equal(t, explicit, got)
	})

	t.Run("explicit -f missing errors", func(t *testing.T) {
		cwd := t.TempDir()
		_, err := resolveComposeFile(cwd, "nope.yml")
		require.Error(t, err)
	})

	t.Run("no compose file errors", func(t *testing.T) {
		cwd := t.TempDir()
		_, err := resolveComposeFile(cwd, "")
		require.Error(t, err)
	})
}
