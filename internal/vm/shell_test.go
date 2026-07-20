package vm

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"bubble/internal/config"
	"bubble/internal/subprocess"

	"github.com/stretchr/testify/require"
	"golang.org/x/term"
)

func TestBuildContainerRunArgs_OrderAndFlags(t *testing.T) {
	args := buildContainerRunArgs("bubble-x", "/home/vmuser/workspace", "wanderer")

	require.Equal(t, []string{
		"shell", "bubble-x", "--",
		"sudo", "nerdctl", "run", "--rm", "-it",
		"--runtime", "runsc",
		"--security-opt=no-new-privileges",
		"--user", "wanderer",
		"-v", "/home/wanderer/.claude:/home/wanderer/.claude",
		"-v", "/home/wanderer/.cursor:/home/wanderer/.cursor",
		"-v", "/home/wanderer/.claude.json:/home/wanderer/.claude.json",
		"-v", "/home/vmuser/workspace:/home/wanderer/bubble",
		"-w", "/home/wanderer/bubble",
		"bubble-agent",
		"bash", "-l",
	}, args)
}

func TestBuildContainerRunArgs_NoNameFlag(t *testing.T) {
	args := buildContainerRunArgs("bubble-x", "/home/vmuser/workspace", "wanderer")

	for _, a := range args {
		require.NotEqual(t, "--name", a)
	}
}

func TestBuildContainerRunArgs_WorkspaceMountNotReadOnly(t *testing.T) {
	args := buildContainerRunArgs("bubble-x", "/home/vmuser/workspace", "wanderer")

	require.Contains(t, args, "/home/vmuser/workspace:/home/wanderer/bubble")
	require.NotContains(t, args, "/home/vmuser/workspace:/home/wanderer/bubble:ro")
}

func TestBuildContainerRunArgs_PureAndDeterministic(t *testing.T) {
	first := buildContainerRunArgs("bubble-x", "/home/vmuser/workspace", "wanderer")
	second := buildContainerRunArgs("bubble-x", "/home/vmuser/workspace", "wanderer")

	require.Equal(t, first, second)
}

// TestBuildContainerRunArgs_CredentialMountsAreReadWrite regression-guards
// the D-06 reversal: all three credential mounts (the two directories plus
// the G-03-21 /root/.claude.json identity file) must be present with no
// ":ro" suffix on any of them.
func TestBuildContainerRunArgs_CredentialMountsAreReadWrite(t *testing.T) {
	args := buildContainerRunArgs("bubble-x", "/home/vmuser/workspace", "wanderer")

	require.Contains(t, args, "/home/wanderer/.claude:/home/wanderer/.claude")
	require.Contains(t, args, "/home/wanderer/.cursor:/home/wanderer/.cursor")
	require.Contains(t, args, "/home/wanderer/.claude.json:/home/wanderer/.claude.json")
	for _, a := range args {
		require.False(t, strings.HasSuffix(a, ":ro"), "no argv element should carry a :ro suffix, got %q", a)
	}
}

// TestBuildContainerRunArgs_UserAndMountsUseRunUserParam proves the runUser
// parameter is genuinely threaded through: two calls with different runUser
// values must produce different --user and mount-path literals.
func TestBuildContainerRunArgs_UserAndMountsUseRunUserParam(t *testing.T) {
	wanderer := buildContainerRunArgs("bubble-x", "/home/vmuser/workspace", "wanderer")
	other := buildContainerRunArgs("bubble-x", "/home/vmuser/workspace", "other")

	require.Contains(t, wanderer, "wanderer")
	require.NotContains(t, wanderer, "other")
	require.Contains(t, other, "other")
	require.NotContains(t, other, "wanderer")

	require.Contains(t, wanderer, "/home/wanderer/.claude:/home/wanderer/.claude")
	require.Contains(t, other, "/home/other/.claude:/home/other/.claude")

	require.Contains(t, wanderer, "/home/vmuser/workspace:/home/wanderer/bubble")
	require.Contains(t, other, "/home/vmuser/workspace:/home/other/bubble")

	require.Contains(t, wanderer, "/home/wanderer/bubble")
	require.Contains(t, other, "/home/other/bubble")
}

func TestRunWithTerminalRestoreOnPanic_RestoresBeforeRepanicking(t *testing.T) {
	origRestore := termRestore
	t.Cleanup(func() { termRestore = origRestore })

	var restoreCalled bool
	var capturedFd int
	termRestore = func(fd int, oldState *term.State) error {
		restoreCalled = true
		capturedFd = fd
		return nil
	}

	require.Panics(t, func() {
		runWithTerminalRestoreOnPanic(42, nil, func() { panic("boom") })
	})

	require.True(t, restoreCalled, "termRestore must be called before the panic propagates")
	require.Equal(t, 42, capturedFd)
}

func TestRunWithTerminalRestoreOnPanic_NoPanicDoesNotCallRestore(t *testing.T) {
	origRestore := termRestore
	t.Cleanup(func() { termRestore = origRestore })

	var restoreCalled bool
	termRestore = func(fd int, oldState *term.State) error {
		restoreCalled = true
		return nil
	}

	require.NotPanics(t, func() {
		runWithTerminalRestoreOnPanic(42, nil, func() {})
	})

	require.False(t, restoreCalled, "termRestore must not be called when fn does not panic")
}

func TestRunContainerShell_MakeRawFailureKillsAndWaitsStartedProcess(t *testing.T) {
	origExec := runShellExec
	origExecCommand := execCommand
	origMakeRaw := termMakeRaw
	origRestore := termRestore
	t.Cleanup(func() {
		runShellExec = origExec
		execCommand = origExecCommand
		termMakeRaw = origMakeRaw
		termRestore = origRestore
	})

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("/home/testuser\n"), nil
	}

	var capturedCmd *exec.Cmd
	execCommand = func(name string, arg ...string) *exec.Cmd {
		capturedCmd = exec.Command("sleep", "5")
		return capturedCmd
	}

	termMakeRaw = func(fd int) (*term.State, error) {
		return nil, errors.New("not a tty (test)")
	}
	termRestore = func(fd int, oldState *term.State) error { return nil }

	t.Setenv("HOME", t.TempDir())

	err := runContainerShell("bubble-testshell-0000000000000000", strings.NewReader(""), io.Discard, io.Discard)
	require.Error(t, err)
	require.Contains(t, err.Error(), "not a tty (test)")

	require.NotNil(t, capturedCmd)
	require.NotNil(t, capturedCmd.ProcessState, "the started process must be killed and waited on, not left running")
}

func TestEnterShell_SuccessPassesThroughStdIO(t *testing.T) {
	origShell := runContainerShell
	origExec := runShellExec
	origCfg := newShellConfig
	origBuild := runBuildImage
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		newShellConfig = origCfg
		runBuildImage = origBuild
	})

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("ok"), nil
	}
	cfg := syncWorkspaceTestConfig(t)
	newShellConfig = func(name string) (config.Config, error) {
		return cfg, nil
	}
	runBuildImage = func(name string, cfg config.Config) error {
		t.Fatal("runBuildImage must not be called when image inspect succeeds")
		return nil
	}

	called := false
	runContainerShell = func(name string, stdin io.Reader, stdout, stderr io.Writer) error {
		called = true
		require.Equal(t, "bubble-testshell-0000000000000000", name)
		require.Equal(t, os.Stdin, stdin)
		require.Equal(t, os.Stdout, stdout)
		require.Equal(t, os.Stderr, stderr)
		return nil
	}

	err := EnterShell("bubble-testshell-0000000000000000", "/tmp/bubble-test-project")
	require.NoError(t, err)
	require.True(t, called)
}

func TestEnterShell_PropagatesContainerExitCodeSilently(t *testing.T) {
	origShell := runContainerShell
	origExec := runShellExec
	origCfg := newShellConfig
	origBuild := runBuildImage
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		newShellConfig = origCfg
		runBuildImage = origBuild
	})

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("ok"), nil
	}
	cfg := syncWorkspaceTestConfig(t)
	newShellConfig = func(name string) (config.Config, error) {
		return cfg, nil
	}
	runBuildImage = func(name string, cfg config.Config) error {
		t.Fatal("runBuildImage must not be called when image inspect succeeds")
		return nil
	}

	runContainerShell = func(name string, stdin io.Reader, stdout, stderr io.Writer) error {
		return fakeExitError(7)
	}

	err := EnterShell("bubble-testshell-0000000000000000", "/tmp/bubble-test-project")
	require.Error(t, err)

	var silentErr *subprocess.SilentExitError
	require.True(t, errors.As(err, &silentErr), "expected a *subprocess.SilentExitError")
	require.Equal(t, 7, silentErr.Code)
	require.NotContains(t, err.Error(), "Failed to enter container shell")
}

func TestEnterShell_WrapsNonExitError(t *testing.T) {
	origShell := runContainerShell
	origExec := runShellExec
	origCfg := newShellConfig
	origBuild := runBuildImage
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		newShellConfig = origCfg
		runBuildImage = origBuild
	})

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("ok"), nil
	}
	cfg := syncWorkspaceTestConfig(t)
	newShellConfig = func(name string) (config.Config, error) {
		return cfg, nil
	}
	runBuildImage = func(name string, cfg config.Config) error {
		t.Fatal("runBuildImage must not be called when image inspect succeeds")
		return nil
	}

	runContainerShell = func(name string, stdin io.Reader, stdout, stderr io.Writer) error {
		return errors.New("exec boom")
	}

	err := EnterShell("bubble-testshell-0000000000000000", "/tmp/bubble-test-project")
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to enter container shell")
	require.Contains(t, err.Error(), "exec boom")
}

// TestEnterShell_AlreadyPrefixedErrorPassesThroughUnmodified proves WR-03:
// an error already formatted by an inner subprocess.WrapExitError call
// (e.g. runContainerShell's own "Failed to resolve sandbox home directory"
// path) is passed straight through by EnterShell instead of being wrapped a
// second time, which would otherwise produce a doubled "bubble: error: ...
// bubble: error: ..." message.
func TestEnterShell_AlreadyPrefixedErrorPassesThroughUnmodified(t *testing.T) {
	origShell := runContainerShell
	origExec := runShellExec
	origCfg := newShellConfig
	origBuild := runBuildImage
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		newShellConfig = origCfg
		runBuildImage = origBuild
	})

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("ok"), nil
	}
	cfg := syncWorkspaceTestConfig(t)
	newShellConfig = func(name string) (config.Config, error) {
		return cfg, nil
	}
	runBuildImage = func(name string, cfg config.Config) error {
		t.Fatal("runBuildImage must not be called when image inspect succeeds")
		return nil
	}

	innerErr := subprocess.WrapExitError("Failed to resolve sandbox home directory", []byte("boom"), fakeExitError(1))
	runContainerShell = func(name string, stdin io.Reader, stdout, stderr io.Writer) error {
		return innerErr
	}

	err := EnterShell("bubble-testshell-0000000000000000", "/tmp/bubble-test-project")
	require.Error(t, err)
	require.Equal(t, innerErr.Error(), err.Error(), "an already-prefixed error must pass through unmodified, not be wrapped a second time")
	require.Equal(t, 1, strings.Count(err.Error(), "bubble: error:"), "the error message must contain exactly one bubble: error: prefix")
}

func TestEnterShell_RebuildsMissingImageAndEnters(t *testing.T) {
	origShell := runContainerShell
	origExec := runShellExec
	origCfg := newShellConfig
	origBuild := runBuildImage
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		newShellConfig = origCfg
		runBuildImage = origBuild
	})

	runShellExec = func(name string, args ...string) ([]byte, error) {
		if len(args) >= 5 && args[0] == "sudo" && args[1] == "nerdctl" && args[2] == "image" && args[3] == "inspect" && args[4] == "bubble-agent" {
			return []byte("Error: no such object: bubble-agent"), fakeExitError(1)
		}
		return []byte("ok"), nil
	}

	sandboxDir := t.TempDir()
	testCfg := config.Config{Name: "bubble-testshell-0000000000000000", SandboxDir: sandboxDir, ContainerdUser: "wanderer"}
	require.NoError(t, os.WriteFile(testCfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))

	var builtName string
	var builtCfg config.Config
	newShellConfig = func(name string) (config.Config, error) {
		return config.Config{Name: name, SandboxDir: sandboxDir}, nil
	}
	runBuildImage = func(name string, cfg config.Config) error {
		builtName = name
		builtCfg = cfg
		return nil
	}

	called := false
	runContainerShell = func(name string, stdin io.Reader, stdout, stderr io.Writer) error {
		called = true
		return nil
	}

	err := EnterShell("bubble-testshell-0000000000000000", "/tmp/bubble-test-project")
	require.NoError(t, err)
	require.True(t, called)
	require.Equal(t, "bubble-testshell-0000000000000000", builtName)
	require.Equal(t, "bubble-testshell-0000000000000000", builtCfg.Name)
}

func TestEnterShell_InspectFailureNonMissingIsReturned(t *testing.T) {
	origShell := runContainerShell
	origExec := runShellExec
	origCfg := newShellConfig
	origBuild := runBuildImage
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		newShellConfig = origCfg
		runBuildImage = origBuild
	})

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("permission denied"), fakeExitError(1)
	}
	newShellConfig = func(name string) (config.Config, error) {
		t.Fatal("newShellConfig must not be called for non-missing inspect errors")
		return config.Config{}, nil
	}
	runBuildImage = func(name string, cfg config.Config) error {
		t.Fatal("runBuildImage must not be called for non-missing inspect errors")
		return nil
	}
	runContainerShell = func(name string, stdin io.Reader, stdout, stderr io.Writer) error {
		t.Fatal("runContainerShell must not be called when inspect fails")
		return nil
	}

	err := EnterShell("bubble-testshell-0000000000000000", "/tmp/bubble-test-project")
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to check bubble-agent image")
	require.Contains(t, err.Error(), "permission denied", "CR-01: the real subprocess diagnostic text must survive into the wrapped error, not just the context string")
}

func TestReadBubbleignore_MissingFileReturnsNilNil(t *testing.T) {
	dir := t.TempDir()

	lines, err := readBubbleignore(dir)
	require.NoError(t, err)
	require.Nil(t, lines)
}

func TestReadBubbleignore_ParsesCommentsAndBlankLines(t *testing.T) {
	dir := t.TempDir()
	content := "foo/\n\n# a comment\n  bar.log  \n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".bubbleignore"), []byte(content), 0o644))

	lines, err := readBubbleignore(dir)
	require.NoError(t, err)
	require.Equal(t, []string{"foo/", "bar.log"}, lines)
}

func TestBuildRsyncArgs_DefaultAndExtraExcludes(t *testing.T) {
	args := buildRsyncArgs([]string{"a/", "b/"}, "/src/", "/dst/")
	require.Equal(t, []string{"rsync", "-a", "--delete", "--exclude", "a/", "--exclude", "b/", "/src/", "/dst/"}, args)
}

func TestBuildRsyncArgs_DuplicatePatternPreservedUnchanged(t *testing.T) {
	args := buildRsyncArgs([]string{"node_modules/", "node_modules/"}, "/src/", "/dst/")
	require.Equal(t, []string{"rsync", "-a", "--delete", "--exclude", "node_modules/", "--exclude", "node_modules/", "/src/", "/dst/"}, args)
}

// syncWorkspaceTestConfig returns a fixed, temp-dir-backed config.Config
// whose RunUserIDsCachePath() is pre-seeded with "1001:1001\n" — used by
// syncWorkspace-exercising tests to override newShellConfig so the new
// post-rsync chown call (D-08) can resolve a cached UID/GID without
// depending on the real config.New/HOME resolution.
func syncWorkspaceTestConfig(t *testing.T) config.Config {
	t.Helper()
	sandboxDir := t.TempDir()
	cfg := config.Config{
		Name:           "bubble-testshell-0000000000000000",
		SandboxDir:     sandboxDir,
		ContainerdUser: "wanderer",
	}
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))
	return cfg
}

func TestSyncWorkspace_CallOrderAndArgs(t *testing.T) {
	origExec := runShellExec
	origCfg := newShellConfig
	t.Cleanup(func() {
		runShellExec = origExec
		newShellConfig = origCfg
	})

	projectDir := t.TempDir()

	cfg := syncWorkspaceTestConfig(t)
	newShellConfig = func(name string) (config.Config, error) { return cfg, nil }

	var calls [][]string
	runShellExec = func(name string, args ...string) ([]byte, error) {
		calls = append(calls, args)
		switch {
		case len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME":
			return []byte("/home/testuser\n"), nil
		case len(args) >= 1 && args[0] == "mkdir":
			return []byte(""), nil
		case len(args) >= 2 && args[0] == "sudo" && args[1] == "rsync":
			return []byte(""), nil
		case len(args) >= 2 && args[0] == "sudo" && args[1] == "chown":
			return []byte(""), nil
		}
		t.Fatalf("unexpected runShellExec args: %v", args)
		return nil, nil
	}

	err := syncWorkspace("bubble-testshell-0000000000000000", projectDir)
	require.NoError(t, err)

	require.Len(t, calls, 4)
	require.Equal(t, []string{"sh", "-c", "echo $HOME"}, calls[0])
	require.Equal(t, []string{"mkdir", "-p", "/home/testuser/workspace"}, calls[1])
	require.Equal(t, []string{"sudo", "rsync", "-a", "--delete",
		"--exclude", "node_modules/", "--exclude", "__pycache__/", "--exclude", ".venv/",
		"--exclude", "venv/", "--exclude", "dist/", "--exclude", "build/", "--exclude", "target/",
		"--exclude", ".next/", "--exclude", "vendor/", "--exclude", "*.pyc",
		projectDir + "/", "/home/testuser/workspace/"}, calls[2])
	require.Equal(t, []string{"sudo", "chown", "-R", "1001:1001", "/home/testuser/workspace"}, calls[3])
}

func TestSyncWorkspace_PrintsSyncBannerOnce(t *testing.T) {
	origExec := runShellExec
	origCfg := newShellConfig
	t.Cleanup(func() {
		runShellExec = origExec
		newShellConfig = origCfg
	})

	projectDir := t.TempDir()

	cfg := syncWorkspaceTestConfig(t)
	newShellConfig = func(name string) (config.Config, error) { return cfg, nil }

	runShellExec = func(name string, args ...string) ([]byte, error) {
		if len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME" {
			return []byte("/home/testuser\n"), nil
		}
		return []byte(""), nil
	}

	origStdout := os.Stdout
	r, w, err := os.Pipe()
	require.NoError(t, err)
	os.Stdout = w
	t.Cleanup(func() { os.Stdout = origStdout })

	err = syncWorkspace("bubble-testshell-0000000000000000", projectDir)
	require.NoError(t, err)
	require.NoError(t, w.Close())

	buf := make([]byte, 1024)
	n, _ := r.Read(buf)
	output := string(buf[:n])

	require.Equal(t, 1, strings.Count(output, "bubble: info: syncing project into sandbox..."))
}

func TestSyncWorkspace_RsyncFailureWrapsError(t *testing.T) {
	origExec := runShellExec
	t.Cleanup(func() { runShellExec = origExec })

	projectDir := t.TempDir()

	runShellExec = func(name string, args ...string) ([]byte, error) {
		switch {
		case len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME":
			return []byte("/home/testuser\n"), nil
		case len(args) >= 1 && args[0] == "mkdir":
			return []byte(""), nil
		case len(args) >= 2 && args[0] == "sudo" && args[1] == "rsync":
			return []byte("rsync failed"), fakeExitError(23)
		}
		t.Fatalf("unexpected runShellExec args: %v", args)
		return nil, nil
	}

	err := syncWorkspace("bubble-testshell-0000000000000000", projectDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to sync project into sandbox")
	require.Contains(t, err.Error(), "rsync failed", "CR-01: the real subprocess diagnostic text must survive into the wrapped error, not just the context string")
}

// TestEnterShell_CallOrderIsImageSyncShell proves EnterShell's simplified
// three-step call order: ensureShellImage -> syncWorkspace ->
// runContainerShell — no credential-sync or credential-readability step
// exists anywhere between syncWorkspace and runContainerShell.
func TestEnterShell_CallOrderIsImageSyncShell(t *testing.T) {
	origShell := runContainerShell
	origExec := runShellExec
	origCfg := newShellConfig
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		newShellConfig = origCfg
	})

	cfg := syncWorkspaceTestConfig(t)
	newShellConfig = func(name string) (config.Config, error) { return cfg, nil }

	var order []string
	runShellExec = func(name string, args ...string) ([]byte, error) {
		switch {
		case len(args) >= 3 && args[0] == "sudo" && args[1] == "nerdctl" && args[2] == "image":
			order = append(order, "image")
			return []byte("ok"), nil
		case len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME":
			order = append(order, "sync")
			return []byte("/home/testuser\n"), nil
		case len(args) >= 1 && args[0] == "mkdir":
			order = append(order, "sync")
			return []byte("ok"), nil
		case len(args) >= 2 && args[0] == "sudo" && args[1] == "rsync":
			order = append(order, "sync")
			return []byte("ok"), nil
		case len(args) >= 2 && args[0] == "sudo" && args[1] == "chown":
			order = append(order, "sync")
			return []byte("ok"), nil
		}
		t.Fatalf("unexpected runShellExec args: %v", args)
		return nil, nil
	}

	runContainerShell = func(name string, stdin io.Reader, stdout, stderr io.Writer) error {
		order = append(order, "shell")
		return nil
	}

	err := EnterShell("bubble-testshell-0000000000000000", t.TempDir())
	require.NoError(t, err)

	require.Equal(t, []string{"image", "sync", "sync", "sync", "sync", "shell"}, order)
}
