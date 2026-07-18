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

// TestSyncClaudeAuthFile_MissingHostFileReturnsEmptyPathNoError proves a
// missing host ~/.claude.json is not an error and never calls runCopy — the
// live-copy path is only ever entered when the host file is present.
// runShellExec IS called in this case (best-effort stale-copy cleanup, see
// TestSyncClaudeAuthFile_MissingHostFileCleansUpStaleGuestCopy for CR-02
// coverage of that specific behavior).
func TestSyncClaudeAuthFile_MissingHostFileReturnsEmptyPathNoError(t *testing.T) {
	origExec := runShellExec
	origCopy := runCopy
	t.Cleanup(func() {
		runShellExec = origExec
		runCopy = origCopy
	})

	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("/home/testuser\n"), nil
	}
	runCopy = func(src, dst string) ([]byte, error) {
		t.Fatal("runCopy must not be called when the host has no ~/.claude.json")
		return nil, nil
	}

	path, err := syncClaudeAuthFile("bubble-testshell-0000000000000000")
	require.NoError(t, err)
	require.Equal(t, "", path)
}

// TestSyncClaudeAuthFile_MissingHostFileCleansUpStaleGuestCopy proves CR-02:
// when the host has no ~/.claude.json, any stale guest-side copy left by an
// earlier session (before a `claude logout`/token rotation) is actively
// removed rather than left to persist indefinitely on the VM disk.
func TestSyncClaudeAuthFile_MissingHostFileCleansUpStaleGuestCopy(t *testing.T) {
	origExec := runShellExec
	origCopy := runCopy
	t.Cleanup(func() {
		runShellExec = origExec
		runCopy = origCopy
	})

	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)

	runCopy = func(src, dst string) ([]byte, error) {
		t.Fatal("runCopy must not be called when the host has no ~/.claude.json")
		return nil, nil
	}

	var rmArgs []string
	runShellExec = func(name string, args ...string) ([]byte, error) {
		switch {
		case len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME":
			return []byte("/home/testuser\n"), nil
		case len(args) >= 1 && args[0] == "rm":
			rmArgs = args
			return []byte(""), nil
		}
		t.Fatalf("unexpected runShellExec args: %v", args)
		return nil, nil
	}

	path, err := syncClaudeAuthFile("bubble-testshell-0000000000000000")
	require.NoError(t, err)
	require.Equal(t, "", path)
	require.Equal(t, []string{"rm", "-f", "/home/testuser/" + config.VMClaudeAuthFile}, rmArgs)
}

// TestSyncClaudeAuthFile_MissingHostFileCleanupFailureIsNonFatal proves the
// CR-02 cleanup is best-effort: a failure to reach the guest (or to remove
// the stale file) must never block a shell session for a host that simply
// has no auth file at all.
func TestSyncClaudeAuthFile_MissingHostFileCleanupFailureIsNonFatal(t *testing.T) {
	origExec := runShellExec
	origCopy := runCopy
	t.Cleanup(func() {
		runShellExec = origExec
		runCopy = origCopy
	})

	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)

	runCopy = func(src, dst string) ([]byte, error) {
		t.Fatal("runCopy must not be called when the host has no ~/.claude.json")
		return nil, nil
	}
	runShellExec = func(name string, args ...string) ([]byte, error) {
		return nil, fakeExitError(1)
	}

	path, err := syncClaudeAuthFile("bubble-testshell-0000000000000000")
	require.NoError(t, err, "cleanup failure must never block a shell session for a host with no auth file")
	require.Equal(t, "", path)
}

func TestSyncClaudeAuthFile_CopiesPresentFileToGuestHomeAndChmods(t *testing.T) {
	origExec := runShellExec
	origCopy := runCopy
	t.Cleanup(func() {
		runShellExec = origExec
		runCopy = origCopy
	})

	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	require.NoError(t, os.WriteFile(filepath.Join(tmpHome, ".claude.json"), []byte(`{"token":"dummy"}`), 0o600))

	var copySrc, copyDst string
	runCopy = func(src, dst string) ([]byte, error) {
		copySrc = src
		copyDst = dst
		return []byte(""), nil
	}

	var chmodArgs, installArgs []string
	runShellExec = func(name string, args ...string) ([]byte, error) {
		switch {
		case len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME":
			return []byte("/home/testuser\n"), nil
		case len(args) >= 1 && args[0] == "install":
			installArgs = args
			return []byte(""), nil
		case len(args) >= 1 && args[0] == "chmod":
			chmodArgs = args
			return []byte(""), nil
		}
		t.Fatalf("unexpected runShellExec args: %v", args)
		return nil, nil
	}

	path, err := syncClaudeAuthFile("bubble-testshell-0000000000000000")
	require.NoError(t, err)

	expectedGuestPath := "/home/testuser/" + config.VMClaudeAuthFile
	require.Equal(t, expectedGuestPath, path)
	require.Equal(t, filepath.Join(tmpHome, ".claude.json"), copySrc)
	require.Equal(t, "bubble-testshell-0000000000000000:"+expectedGuestPath, copyDst)
	require.Equal(t, []string{"install", "-m", "0600", "/dev/null", expectedGuestPath}, installArgs, "WR-01: the destination must be pre-locked to 0600 before the copy lands")
	require.Equal(t, []string{"chmod", "0600", expectedGuestPath}, chmodArgs)
}

// TestSyncClaudeAuthFile_PreLockFailureWrapsError proves WR-01's pre-lock
// step (install -m 0600 /dev/null <dest>) surfaces its own wrapped error and
// never proceeds to runCopy if it fails.
func TestSyncClaudeAuthFile_PreLockFailureWrapsError(t *testing.T) {
	origExec := runShellExec
	origCopy := runCopy
	t.Cleanup(func() {
		runShellExec = origExec
		runCopy = origCopy
	})

	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	require.NoError(t, os.WriteFile(filepath.Join(tmpHome, ".claude.json"), []byte(`{"token":"dummy"}`), 0o600))

	runCopy = func(src, dst string) ([]byte, error) {
		t.Fatal("runCopy must not be called when the pre-lock install fails")
		return nil, nil
	}
	runShellExec = func(name string, args ...string) ([]byte, error) {
		switch {
		case len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME":
			return []byte("/home/testuser\n"), nil
		case len(args) >= 1 && args[0] == "install":
			return []byte("install failed"), fakeExitError(1)
		}
		t.Fatalf("unexpected runShellExec args: %v", args)
		return nil, nil
	}

	path, err := syncClaudeAuthFile("bubble-testshell-0000000000000000")
	require.Error(t, err)
	require.Equal(t, "", path)
	require.Contains(t, err.Error(), "Failed to pre-lock sandboxed ~/.claude.json copy destination")
	require.Contains(t, err.Error(), "install failed")
}

func TestSyncClaudeAuthFile_CopyFailureWrapsError(t *testing.T) {
	origExec := runShellExec
	origCopy := runCopy
	t.Cleanup(func() {
		runShellExec = origExec
		runCopy = origCopy
	})

	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	require.NoError(t, os.WriteFile(filepath.Join(tmpHome, ".claude.json"), []byte(`{"token":"dummy"}`), 0o600))

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("/home/testuser\n"), nil
	}
	runCopy = func(src, dst string) ([]byte, error) {
		return []byte("copy failed"), fakeExitError(1)
	}

	path, err := syncClaudeAuthFile("bubble-testshell-0000000000000000")
	require.Error(t, err)
	require.Equal(t, "", path)
	require.Contains(t, err.Error(), "Failed to copy ~/.claude.json into sandbox")
	require.Contains(t, err.Error(), "copy failed", "CR-01: the real subprocess diagnostic text must survive into the wrapped error, not just the context string")
}

func TestSyncClaudeAuthFile_ChmodFailureWrapsError(t *testing.T) {
	origExec := runShellExec
	origCopy := runCopy
	t.Cleanup(func() {
		runShellExec = origExec
		runCopy = origCopy
	})

	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	require.NoError(t, os.WriteFile(filepath.Join(tmpHome, ".claude.json"), []byte(`{"token":"dummy"}`), 0o600))

	runCopy = func(src, dst string) ([]byte, error) {
		return []byte(""), nil
	}
	runShellExec = func(name string, args ...string) ([]byte, error) {
		switch {
		case len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME":
			return []byte("/home/testuser\n"), nil
		case len(args) >= 1 && args[0] == "install":
			return []byte(""), nil
		case len(args) >= 1 && args[0] == "chmod":
			return []byte("chmod failed"), fakeExitError(1)
		}
		t.Fatalf("unexpected runShellExec args: %v", args)
		return nil, nil
	}

	path, err := syncClaudeAuthFile("bubble-testshell-0000000000000000")
	require.Error(t, err)
	require.Equal(t, "", path)
	require.Contains(t, err.Error(), "Failed to set permissions on sandboxed ~/.claude.json copy")
	require.Contains(t, err.Error(), "chmod failed", "CR-01: the real subprocess diagnostic text must survive into the wrapped error, not just the context string")
}

func TestBuildContainerRunArgs_OrderAndFlags(t *testing.T) {
	args := buildContainerRunArgs("bubble-x", "/Users/u/.claude", "/Users/u/.cursor", "/home/vmuser/workspace", "")

	require.Equal(t, []string{
		"shell", "bubble-x", "--",
		"sudo", "nerdctl", "run", "--rm", "-it",
		"--runtime", "runsc",
		"-v", "/Users/u/.claude:/root/.claude:ro",
		"-v", "/Users/u/.cursor:/root/.cursor:ro",
		"-v", "/home/vmuser/workspace:/bubble",
		"-w", "/bubble",
		"bubble-agent",
		"bash", "-l",
	}, args)
}

func TestBuildContainerRunArgs_NoNameFlag(t *testing.T) {
	args := buildContainerRunArgs("bubble-x", "/Users/u/.claude", "/Users/u/.cursor", "/home/vmuser/workspace", "")

	for _, a := range args {
		require.NotEqual(t, "--name", a)
	}
}

func TestBuildContainerRunArgs_WorkspaceMountNotReadOnly(t *testing.T) {
	args := buildContainerRunArgs("bubble-x", "/Users/u/.claude", "/Users/u/.cursor", "/home/vmuser/workspace", "")

	require.Contains(t, args, "/home/vmuser/workspace:/bubble")
	require.NotContains(t, args, "/home/vmuser/workspace:/bubble:ro")
}

func TestBuildContainerRunArgs_PureAndDeterministic(t *testing.T) {
	first := buildContainerRunArgs("bubble-x", "/Users/u/.claude", "/Users/u/.cursor", "/home/vmuser/workspace", "")
	second := buildContainerRunArgs("bubble-x", "/Users/u/.claude", "/Users/u/.cursor", "/home/vmuser/workspace", "")

	require.Equal(t, first, second)
}

func TestBuildContainerRunArgs_IncludesClaudeJSONMountWhenPathNonEmpty(t *testing.T) {
	args := buildContainerRunArgs("bubble-x", "/Users/u/.claude", "/Users/u/.cursor", "/home/vmuser/workspace", "/g/bubble-claude-auth.json")

	require.Equal(t, []string{
		"shell", "bubble-x", "--",
		"sudo", "nerdctl", "run", "--rm", "-it",
		"--runtime", "runsc",
		"-v", "/Users/u/.claude:/root/.claude:ro",
		"-v", "/Users/u/.cursor:/root/.cursor:ro",
		"-v", "/g/bubble-claude-auth.json:/root/.claude.json:ro",
		"-v", "/home/vmuser/workspace:/bubble",
		"-w", "/bubble",
		"bubble-agent",
		"bash", "-l",
	}, args)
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

	err := runContainerShell("bubble-testshell-0000000000000000", "", strings.NewReader(""), io.Discard, io.Discard)
	require.Error(t, err)
	require.Contains(t, err.Error(), "not a tty (test)")

	require.NotNil(t, capturedCmd)
	require.NotNil(t, capturedCmd.ProcessState, "the started process must be killed and waited on, not left running")
}

func TestEnterShell_SuccessPassesThroughStdIO(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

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
	newShellConfig = func(name string) (config.Config, error) {
		return config.Config{}, nil
	}
	runBuildImage = func(name string, cfg config.Config) error {
		t.Fatal("runBuildImage must not be called when image inspect succeeds")
		return nil
	}

	called := false
	runContainerShell = func(name, vmClaudeJSONPath string, stdin io.Reader, stdout, stderr io.Writer) error {
		called = true
		require.Equal(t, "bubble-testshell-0000000000000000", name)
		require.Equal(t, "", vmClaudeJSONPath)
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
	t.Setenv("HOME", t.TempDir())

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
	newShellConfig = func(name string) (config.Config, error) {
		return config.Config{}, nil
	}
	runBuildImage = func(name string, cfg config.Config) error {
		t.Fatal("runBuildImage must not be called when image inspect succeeds")
		return nil
	}

	runContainerShell = func(name, vmClaudeJSONPath string, stdin io.Reader, stdout, stderr io.Writer) error {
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
	t.Setenv("HOME", t.TempDir())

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
	newShellConfig = func(name string) (config.Config, error) {
		return config.Config{}, nil
	}
	runBuildImage = func(name string, cfg config.Config) error {
		t.Fatal("runBuildImage must not be called when image inspect succeeds")
		return nil
	}

	runContainerShell = func(name, vmClaudeJSONPath string, stdin io.Reader, stdout, stderr io.Writer) error {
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
	t.Setenv("HOME", t.TempDir())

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
	newShellConfig = func(name string) (config.Config, error) {
		return config.Config{}, nil
	}
	runBuildImage = func(name string, cfg config.Config) error {
		t.Fatal("runBuildImage must not be called when image inspect succeeds")
		return nil
	}

	innerErr := subprocess.WrapExitError("Failed to resolve sandbox home directory", []byte("boom"), fakeExitError(1))
	runContainerShell = func(name, vmClaudeJSONPath string, stdin io.Reader, stdout, stderr io.Writer) error {
		return innerErr
	}

	err := EnterShell("bubble-testshell-0000000000000000", "/tmp/bubble-test-project")
	require.Error(t, err)
	require.Equal(t, innerErr.Error(), err.Error(), "an already-prefixed error must pass through unmodified, not be wrapped a second time")
	require.Equal(t, 1, strings.Count(err.Error(), "bubble: error:"), "the error message must contain exactly one bubble: error: prefix")
}

func TestEnterShell_RebuildsMissingImageAndEnters(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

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

	var builtName string
	var builtCfg config.Config
	newShellConfig = func(name string) (config.Config, error) {
		return config.Config{Name: name, SandboxDir: "/tmp/sandbox"}, nil
	}
	runBuildImage = func(name string, cfg config.Config) error {
		builtName = name
		builtCfg = cfg
		return nil
	}

	called := false
	runContainerShell = func(name, vmClaudeJSONPath string, stdin io.Reader, stdout, stderr io.Writer) error {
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
	t.Setenv("HOME", t.TempDir())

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
	runContainerShell = func(name, vmClaudeJSONPath string, stdin io.Reader, stdout, stderr io.Writer) error {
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

func TestSyncWorkspace_CallOrderAndArgs(t *testing.T) {
	origExec := runShellExec
	t.Cleanup(func() { runShellExec = origExec })

	projectDir := t.TempDir()

	var calls [][]string
	runShellExec = func(name string, args ...string) ([]byte, error) {
		calls = append(calls, args)
		switch {
		case len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME":
			return []byte("/home/testuser\n"), nil
		case len(args) >= 1 && args[0] == "mkdir":
			return []byte(""), nil
		case len(args) >= 1 && args[0] == "rsync":
			return []byte(""), nil
		}
		t.Fatalf("unexpected runShellExec args: %v", args)
		return nil, nil
	}

	err := syncWorkspace("bubble-testshell-0000000000000000", projectDir)
	require.NoError(t, err)

	require.Len(t, calls, 3)
	require.Equal(t, []string{"sh", "-c", "echo $HOME"}, calls[0])
	require.Equal(t, []string{"mkdir", "-p", "/home/testuser/workspace"}, calls[1])
	require.Equal(t, []string{"rsync", "-a", "--delete",
		"--exclude", "node_modules/", "--exclude", "__pycache__/", "--exclude", ".venv/",
		"--exclude", "venv/", "--exclude", "dist/", "--exclude", "build/", "--exclude", "target/",
		"--exclude", ".next/", "--exclude", "vendor/", "--exclude", "*.pyc",
		projectDir + "/", "/home/testuser/workspace/"}, calls[2])
}

func TestSyncWorkspace_PrintsSyncBannerOnce(t *testing.T) {
	origExec := runShellExec
	t.Cleanup(func() { runShellExec = origExec })

	projectDir := t.TempDir()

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
		case len(args) >= 1 && args[0] == "rsync":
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

func TestCheckCredentialReadable_BothReadableReturnsNil(t *testing.T) {
	origExec := runShellExec
	t.Cleanup(func() { runShellExec = origExec })

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("claude-readable\ncursor-readable\n"), nil
	}

	err := checkCredentialReadable("bubble-testshell-0000000000000000", "")
	require.NoError(t, err)
}

func TestCheckCredentialReadable_ClaudeUnreadable(t *testing.T) {
	origExec := runShellExec
	t.Cleanup(func() { runShellExec = origExec })

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("claude-unreadable\ncursor-readable\n"), nil
	}

	err := checkCredentialReadable("bubble-testshell-0000000000000000", "")
	require.Error(t, err)
	require.Contains(t, err.Error(), "~/.claude is not readable inside the sandbox")
	require.Contains(t, err.Error(), "ls -la ~/.claude")
	require.NotContains(t, err.Error(), "~/.cursor is not readable inside the sandbox")
}

func TestCheckCredentialReadable_CursorUnreadable(t *testing.T) {
	origExec := runShellExec
	t.Cleanup(func() { runShellExec = origExec })

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("claude-readable\ncursor-unreadable\n"), nil
	}

	err := checkCredentialReadable("bubble-testshell-0000000000000000", "")
	require.Error(t, err)
	require.Contains(t, err.Error(), "~/.cursor is not readable inside the sandbox")
	require.Contains(t, err.Error(), "ls -la ~/.cursor")
	require.NotContains(t, err.Error(), "~/.claude is not readable inside the sandbox")
}

func TestCheckCredentialReadable_BothUnreadableAccumulatesBoth(t *testing.T) {
	origExec := runShellExec
	t.Cleanup(func() { runShellExec = origExec })

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("claude-unreadable\ncursor-unreadable\n"), nil
	}

	err := checkCredentialReadable("bubble-testshell-0000000000000000", "")
	require.Error(t, err)
	require.Contains(t, err.Error(), "~/.claude is not readable inside the sandbox")
	require.Contains(t, err.Error(), "~/.cursor is not readable inside the sandbox")
}

func TestCheckCredentialReadable_ProbeSubprocessFailureWraps(t *testing.T) {
	origExec := runShellExec
	t.Cleanup(func() { runShellExec = origExec })

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("permission denied"), fakeExitError(1)
	}

	err := checkCredentialReadable("bubble-testshell-0000000000000000", "")
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to check credential readability")
	require.Contains(t, err.Error(), "permission denied", "CR-01: the real subprocess diagnostic text must survive into the wrapped error, not just the context string")
	require.NotContains(t, err.Error(), "is not readable inside the sandbox")
}

func TestCheckCredentialReadable_ClaudeJSONUnreadable(t *testing.T) {
	origExec := runShellExec
	t.Cleanup(func() { runShellExec = origExec })

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("claude-readable\ncursor-readable\nclaude-json-unreadable\n"), nil
	}

	err := checkCredentialReadable("bubble-testshell-0000000000000000", "/g/bubble-claude-auth.json")
	require.Error(t, err)
	require.Contains(t, err.Error(), "~/.claude.json is not readable inside the sandbox")
	require.Contains(t, err.Error(), "ls -la ~/.claude.json")
}

func TestCheckCredentialReadable_ClaudeJSONReadableWithOthers(t *testing.T) {
	origExec := runShellExec
	t.Cleanup(func() { runShellExec = origExec })

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("claude-readable\ncursor-readable\nclaude-json-readable\n"), nil
	}

	err := checkCredentialReadable("bubble-testshell-0000000000000000", "/g/bubble-claude-auth.json")
	require.NoError(t, err)
}

func TestCheckCredentialReadable_OmitsClaudeJSONMountAndProbeWhenPathEmpty(t *testing.T) {
	origExec := runShellExec
	t.Cleanup(func() { runShellExec = origExec })

	var capturedArgs []string
	runShellExec = func(name string, args ...string) ([]byte, error) {
		capturedArgs = args
		return []byte("claude-readable\ncursor-readable\n"), nil
	}

	err := checkCredentialReadable("bubble-testshell-0000000000000000", "")
	require.NoError(t, err)

	for _, a := range capturedArgs {
		require.NotContains(t, a, "/root/.claude.json")
	}
}

func TestEnterShell_CallOrderIsImageSyncCredentialShell(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	origShell := runContainerShell
	origExec := runShellExec
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
	})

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
		case len(args) >= 1 && args[0] == "rsync":
			order = append(order, "sync")
			return []byte("ok"), nil
		case len(args) >= 1 && args[0] == "rm":
			// Best-effort stale guest-side ~/.claude.json cleanup (CR-02):
			// the test's HOME has no .claude.json, so syncClaudeAuthFile
			// takes the absent-host-file branch and issues this cleanup
			// call before checkCredentialReadable runs.
			order = append(order, "credential-cleanup")
			return []byte("ok"), nil
		case len(args) >= 3 && args[0] == "sudo" && args[1] == "nerdctl" && args[2] == "run":
			order = append(order, "credential")
			return []byte("claude-readable\ncursor-readable\n"), nil
		}
		t.Fatalf("unexpected runShellExec args: %v", args)
		return nil, nil
	}

	runContainerShell = func(name, vmClaudeJSONPath string, stdin io.Reader, stdout, stderr io.Writer) error {
		order = append(order, "shell")
		return nil
	}

	err := EnterShell("bubble-testshell-0000000000000000", t.TempDir())
	require.NoError(t, err)

	require.Equal(t, []string{"image", "sync", "sync", "sync", "sync", "credential-cleanup", "credential", "shell"}, order)
}
