package vm

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"bubble/internal/config"
	"bubble/internal/subprocess"

	"github.com/stretchr/testify/require"
)

func TestBuildContainerCommandArgs_BareDefault(t *testing.T) {
	cfg := bareRunArgsTestConfig(t, "bubble-x", "wanderer")
	args, err := buildContainerCommandArgs("bubble-x", "/home/vmuser/workspace", cfg, "", "bubble-x-run-abc", []string{"claude", "-p", "do the task"})
	require.NoError(t, err)

	require.Equal(t, []string{
		"shell", "bubble-x", "--",
		"sudo", "nerdctl", "run", "--rm", "-i",
		"--name", "bubble-x-run-abc",
		"--runtime", "runsc",
		"--security-opt=no-new-privileges",
		"--user", "wanderer",
		"-e", "BUBBLE_DIR=/home/wanderer/bubble/proj",
		"-v", "/home/vmuser/workspace:/home/wanderer/bubble/proj",
		"-w", "/home/wanderer/bubble/proj",
		"--label", "bubble.session=bubble-x",
		"bubble-agent",
		"bash", "-lc", `exec "$@"`, "bubble-run",
		"claude", "-p", "do the task",
	}, args)
}

func TestBuildContainerCommandArgs_NeverAllocatesATTY(t *testing.T) {
	cfg := bareRunArgsTestConfig(t, "bubble-x", "wanderer")
	args, err := buildContainerCommandArgs("bubble-x", "/home/vmuser/workspace", cfg, "", "bubble-x-run-abc", []string{"true"})
	require.NoError(t, err)
	for _, a := range args {
		require.NotEqual(t, "-it", a)
		require.NotEqual(t, "-t", a)
	}
}

func TestBuildContainerCommandArgs_ShellMetacharactersStayOneArgument(t *testing.T) {
	cfg := bareRunArgsTestConfig(t, "bubble-x", "wanderer")
	hostile := `a; rm -rf ~ && $(id) "q"`
	args, err := buildContainerCommandArgs("bubble-x", "/home/vmuser/workspace", cfg, "", "bubble-x-run-abc", []string{"echo", hostile})
	require.NoError(t, err)
	require.Equal(t, []string{"echo", hostile}, args[len(args)-2:])
	require.Equal(t, `exec "$@"`, args[len(args)-4])
}

func TestBuildContainerCommandArgs_CarriesPresetMountsAndNetwork(t *testing.T) {
	cfg := buildContainerRunArgsTestConfig(t, "bubble-x", "wanderer")
	shellArgs := mustRunArgs(t, "bubble-x", "/home/vmuser/workspace", cfg, nil, "proj-net")
	runArgs, err := buildContainerCommandArgs("bubble-x", "/home/vmuser/workspace", cfg, "proj-net", "bubble-x-run-abc", []string{"true"})
	require.NoError(t, err)

	shellPrefix := shellArgs[:len(shellArgs)-2]
	runPrefix := runArgs[:len(runArgs)-5]
	itAt := indexOf(shellPrefix, "-it")
	require.Equal(t, []string{"-i", "--name", "bubble-x-run-abc"}, runPrefix[itAt:itAt+3])
	runPrefix = append(append([]string{}, runPrefix[:itAt]...), runPrefix[itAt+3:]...)
	require.Equal(t, []string{"-it", "--detach-keys", unusedDetachKeys, "--name", "bubble-x-shell-abc"}, shellPrefix[itAt:itAt+5])
	shellPrefix = append(append([]string{}, shellPrefix[:itAt]...), shellPrefix[itAt+5:]...)
	require.Equal(t, shellPrefix, runPrefix, "run must launch the same sandbox as shell, differing only in tty, container name and command")
}

func stubRunContainerCommandDeps(t *testing.T, removed *[]string) {
	routeShellOutputToShellExec(t)
	t.Helper()
	origExec := runShellExec
	origExecCommand := execCommand
	origName := newContainerName
	origNotify := notifyRunSignals
	origStop := stopRunSignals
	origCleanup := runCleanupExec
	t.Cleanup(func() {
		runCleanupExec = origCleanup
		runShellExec = origExec
		execCommand = origExecCommand
		newContainerName = origName
		notifyRunSignals = origNotify
		stopRunSignals = origStop
	})
	newContainerName = func(config.Config, string) (string, error) { return "bubble-test-run-abc", nil }
	notifyRunSignals = func(c chan<- os.Signal) {}
	stopRunSignals = func(c chan<- os.Signal) {}
	runCleanupExec = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		*removed = append(*removed, strings.Join(args[len(args)-2:], ""))
		return nil, nil
	}
	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("/home/testuser\n"), nil
	}
}

func TestRunContainerCommand_WiresStdioAndArgv(t *testing.T) {
	var removed []string
	stubRunContainerCommandDeps(t, &removed)
	var gotArgs []string
	execCommand = func(name string, arg ...string) *exec.Cmd {
		require.Equal(t, "limactl", name)
		gotArgs = arg
		return exec.Command("sh", "-c", `read line; echo "out:$line"; echo err >&2; exit 3`)
	}
	cfg := bareRunArgsTestConfig(t, "bubble-testshell-0000000000000000", "wanderer")

	var stdout, stderr bytes.Buffer
	err := runContainerCommand("bubble-testshell-0000000000000000", cfg, "", []string{"cat"}, strings.NewReader("hello\n"), &stdout, &stderr)

	var exitErr *exec.ExitError
	require.True(t, errors.As(err, &exitErr))
	require.Equal(t, 3, exitErr.ExitCode())
	require.Equal(t, "out:hello\n", stdout.String())
	require.Equal(t, "err\n", stderr.String())
	require.Equal(t, "cat", gotArgs[len(gotArgs)-1])
	require.Contains(t, gotArgs, "/home/testuser/"+workspaceRelPathFor("bubble-testshell-0000000000000000", cfg)+":/home/wanderer/bubble/proj")
	require.Equal(t, []string{"bubble-test-run-abc"}, removed, "the named container is removed after every run")
	require.Equal(t, []string{"--", "sudo", "sh", "-c", startRunScript, "bubble-start", "bubble-test-run-abc", "nerdctl", "run"}, gotArgs[2:11])
}

func TestRunContainerCommand_SignalRemovesContainerAndKillsClient(t *testing.T) {
	var cleaned atomic.Bool
	sigs, result := interruptedRun(t, io.Discard, "exec sleep 30", func(context.Context) ([]byte, error) {
		cleaned.Store(true)
		return nil, nil
	})
	sigs <- syscall.SIGTERM

	err := awaitRun(t, result)
	require.ErrorContains(t, err, "bubble: error: interrupted")
	require.ErrorContains(t, err, "bubble-test-run-abc")
	require.True(t, cleaned.Load(), "the remote container must be removed, since killing the local limactl does not stop it")
}

func TestRunContainerCommand_SignalBeforeTheStartRunsNothing(t *testing.T) {
	var removed []string
	stubRunContainerCommandDeps(t, &removed)
	notifyRunSignals = func(c chan<- os.Signal) { c <- syscall.SIGTERM }
	started := filepath.Join(t.TempDir(), "started")
	execCommand = func(string, ...string) *exec.Cmd { return exec.Command("touch", started) }
	cfg := bareRunArgsTestConfig(t, "bubble-testshell-0000000000000000", "wanderer")

	err := runContainerCommand("bubble-testshell-0000000000000000", cfg, "", []string{"claude"}, strings.NewReader(""), io.Discard, io.Discard)

	require.ErrorContains(t, err, "interrupted by terminated before the command started")
	require.NoFileExists(t, started)
}

func interruptedRun(t *testing.T, stderr io.Writer, script string, cleanup func(ctx context.Context) ([]byte, error)) (chan<- os.Signal, <-chan error) {
	t.Helper()
	var removed []string
	stubRunContainerCommandDeps(t, &removed)
	registered := make(chan chan<- os.Signal, 1)
	notifyRunSignals = func(c chan<- os.Signal) { registered <- c }
	started := filepath.Join(t.TempDir(), "started")
	execCommand = func(string, ...string) *exec.Cmd {
		return exec.Command("sh", "-c", "touch \"$0\"; "+script, started)
	}
	runCleanupExec = func(ctx context.Context, _ string, _ ...string) ([]byte, error) { return cleanup(ctx) }
	cfg := bareRunArgsTestConfig(t, "bubble-testshell-0000000000000000", "wanderer")
	result := make(chan error, 1)
	go func() {
		result <- runContainerCommand("bubble-testshell-0000000000000000", cfg, "", []string{"claude"}, strings.NewReader(""), io.Discard, stderr)
	}()
	var sigs chan<- os.Signal
	select {
	case sigs = <-registered:
	case <-time.After(5 * time.Second):
		t.Fatal("run never registered for signals")
	}
	require.Eventually(t, func() bool {
		_, err := os.Stat(started)
		return err == nil
	}, 5*time.Second, 5*time.Millisecond, "the command never started")
	return sigs, result
}

func awaitCleanup(t *testing.T, cleaning <-chan struct{}) {
	t.Helper()
	select {
	case <-cleaning:
	case <-time.After(10 * time.Second):
		t.Fatal("cleanup never started")
	}
}

func awaitRun(t *testing.T, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("run did not return")
		return nil
	}
}

func TestRunContainerCommand_ReportsContainerItCouldNotRemove(t *testing.T) {
	sigs, result := interruptedRun(t, io.Discard, "exec sleep 30", func(context.Context) ([]byte, error) {
		return []byte("the container is still listed\n"), fakeExitError(1)
	})
	sigs <- syscall.SIGTERM
	err := awaitRun(t, result)
	require.ErrorContains(t, err, "interrupted by terminated")
	require.ErrorContains(t, err, "still listed")
	require.ErrorContains(t, err, "limactl shell bubble-testshell-0000000000000000 -- sudo nerdctl rm -f bubble-test-run-abc")
	require.Contains(t, err.Error(), "could not confirm")
}

func setRunSignalGrace(t *testing.T, d time.Duration) {
	t.Helper()
	orig := runSignalGrace
	t.Cleanup(func() { runSignalGrace = orig })
	runSignalGrace = d
}

func TestRunContainerCommand_ClosingTheTerminalDoesNotStopCleanup(t *testing.T) {
	cases := map[string]struct {
		grace  time.Duration
		repeat os.Signal
	}{
		"hangup sent twice":             {grace: 0, repeat: syscall.SIGHUP},
		"another signal right after it": {grace: time.Minute, repeat: syscall.SIGTERM},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			setRunSignalGrace(t, tc.grace)
			cleaning := make(chan struct{})
			sigs, result := interruptedRun(t, io.Discard, "exec sleep 30", func(ctx context.Context) ([]byte, error) {
				close(cleaning)
				select {
				case <-time.After(200 * time.Millisecond):
					return nil, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			})
			sigs <- syscall.SIGHUP
			awaitCleanup(t, cleaning)
			sigs <- tc.repeat
			require.ErrorContains(t, awaitRun(t, result), "was removed")
		})
	}
}

func TestRunContainerCommand_SuccessIsKeptWhenASignalArrivesDuringCleanup(t *testing.T) {
	cleaning := make(chan struct{})
	sigs, result := interruptedRun(t, io.Discard, "exit 0", func(context.Context) ([]byte, error) {
		close(cleaning)
		time.Sleep(200 * time.Millisecond)
		return nil, nil
	})
	awaitCleanup(t, cleaning)
	sigs <- syscall.SIGTERM
	require.NoError(t, awaitRun(t, result))
}

func TestRunContainerCommand_FinishedCleanupIsNotReportedAsStopped(t *testing.T) {
	setRunSignalGrace(t, 0)
	cleaning := make(chan struct{})
	sigs, result := interruptedRun(t, io.Discard, "exec sleep 30", func(ctx context.Context) ([]byte, error) {
		close(cleaning)
		<-ctx.Done()
		return nil, nil
	})
	sigs <- os.Interrupt
	awaitCleanup(t, cleaning)
	sigs <- os.Interrupt
	require.ErrorContains(t, awaitRun(t, result), "was removed")
}

func TestRunContainerCommand_SecondSignalStopsCleanup(t *testing.T) {
	setRunSignalGrace(t, 0)
	cleaning := make(chan struct{})
	sigs, result := interruptedRun(t, io.Discard, "exec sleep 30", func(ctx context.Context) ([]byte, error) {
		close(cleaning)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	sigs <- os.Interrupt
	awaitCleanup(t, cleaning)
	sigs <- os.Interrupt
	err := awaitRun(t, result)
	require.ErrorContains(t, err, "stopped by a second signal")
	require.ErrorContains(t, err, "nerdctl rm -f")
}

func TestRunContainerCommand_CleanupTimesOut(t *testing.T) {
	orig := runCleanupTimeout
	t.Cleanup(func() { runCleanupTimeout = orig })
	runCleanupTimeout = 50 * time.Millisecond
	sigs, result := interruptedRun(t, io.Discard, "exec sleep 30", func(ctx context.Context) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	sigs <- syscall.SIGTERM
	require.ErrorContains(t, awaitRun(t, result), "timed out")
}

func TestRunContainerCommand_SignalAfterExitDoesNotStopCleanup(t *testing.T) {
	cleaning, finish := make(chan struct{}), make(chan struct{})
	sigs, result := interruptedRun(t, io.Discard, "exit 130", func(ctx context.Context) ([]byte, error) {
		close(cleaning)
		select {
		case <-finish:
			return nil, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	awaitCleanup(t, cleaning)
	sigs <- os.Interrupt
	time.Sleep(50 * time.Millisecond)
	close(finish)
	err := awaitRun(t, result)
	require.ErrorContains(t, err, "interrupted by interrupt")
	require.ErrorContains(t, err, "was removed")
}

func TestRunContainerCommand_FailedCleanupKeepsExitCodeAndWarns(t *testing.T) {
	var stderr bytes.Buffer
	_, result := interruptedRun(t, &stderr, "exit 3", func(context.Context) ([]byte, error) { return nil, fakeExitError(1) })
	var exitErr *exec.ExitError
	require.ErrorAs(t, awaitRun(t, result), &exitErr)
	require.Equal(t, 3, exitErr.ExitCode())
	require.Contains(t, stderr.String(), "bubble: warning: could not confirm")
}

func TestRemoveRunContainer_NeverPassesTheWholeName(t *testing.T) {
	orig := runCleanupExec
	t.Cleanup(func() { runCleanupExec = orig })
	var got []string
	runCleanupExec = func(_ context.Context, _ string, args ...string) ([]byte, error) { got = args; return nil, nil }
	require.NoError(t, removeRunContainer(context.Background(), "vm", "bubble-x-run-abc"))
	require.NotContains(t, strings.Join(got, " "), "bubble-x-run-abc", "pkill -f would match and kill the cleanup itself")
	require.Equal(t, []string{"b", "ubble-x-run-abc"}, got[len(got)-2:])
}

func TestNewRunContainerName_UniqueAndScopedToSandbox(t *testing.T) {
	cfg := config.Config{MainRepo: "proj", Name: "bubble-proj-0123456789abcdef"}
	a, err := newContainerName(cfg, "run")
	require.NoError(t, err)
	b, err := newContainerName(cfg, "run")
	require.NoError(t, err)
	require.NotEqual(t, a, b)
	require.True(t, strings.HasPrefix(a, cfg.Name+"-run-"))
	require.Regexp(t, `^[a-zA-Z0-9][a-zA-Z0-9_.-]+$`, a, "must be a valid nerdctl container name")
}

func stubRunCommandVM(t *testing.T, order *[]string, live []string) {
	t.Helper()
	origCmd := runContainerCommand
	origExec := runShellExec
	origPush := runRsyncPush
	t.Cleanup(func() {
		runContainerCommand = origCmd
		runShellExec = origExec
		runRsyncPush = origPush
	})

	stageFakeLimaSSHConfig(t, "bubble-testshell-0000000000000000")
	routeShellOutputToShellExec(t)
	origWrite := writeWorkspaceSyncSentinel
	t.Cleanup(func() { writeWorkspaceSyncSentinel = origWrite })
	stubClearSentinel(t)
	stubUnfinishedCopy(t, false)
	writeWorkspaceSyncSentinel = func(string, config.Config) error {
		*order = append(*order, "mark")
		return nil
	}

	runShellExec = func(name string, args ...string) ([]byte, error) {
		switch {
		case len(args) >= 4 && args[2] == "network" && args[3] == "inspect":
			return []byte("no such object"), fakeExitError(1)
		case len(args) >= 3 && args[0] == "sudo" && args[1] == "nerdctl" && args[2] == "ps":
			*order = append(*order, "guard")
			return []byte(strings.Join(live, "\n")), nil
		case len(args) >= 3 && args[0] == "sudo" && args[1] == "nerdctl" && args[2] == "image":
			*order = append(*order, "image")
			return []byte("ok"), nil
		case len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME":
			return []byte("/home/testuser\n"), nil
		case len(args) >= 1 && args[0] == "mkdir":
			return []byte("ok"), nil
		case len(args) >= 2 && args[0] == "sudo" && args[1] == "chown":
			return []byte("ok"), nil
		}
		t.Fatalf("unexpected runShellExec args: %v", args)
		return nil, nil
	}
	runRsyncPush = func(args ...string) ([]byte, error) {
		*order = append(*order, "sync")
		return []byte("ok"), nil
	}
}

func TestRunCommand_CallOrderIsImageGuardSyncMarkRun(t *testing.T) {
	var order []string
	stubRunCommandVM(t, &order, nil)
	cfg := syncWorkspaceTestConfig(t)

	var gotCommand []string
	runContainerCommand = func(vmName string, cfg config.Config, networkName string, command []string, stdin io.Reader, stdout, stderr io.Writer) error {
		order = append(order, "run")
		gotCommand = command
		return nil
	}

	err := RunCommand("bubble-testshell-0000000000000000", cfg, t.TempDir(), "", []string{"claude", "-p", "x"}, WorkspaceSync)
	require.NoError(t, err)
	require.Equal(t, []string{"image", "guard", "guard", "guard", "guard", "sync", "mark", "run"}, order,
		"one concurrent-run check, then session, compose and export checks under the lock")
	require.Equal(t, []string{"claude", "-p", "x"}, gotCommand)
}

func TestRunCommand_NoSyncChecksForConcurrentRunButNeverResyncs(t *testing.T) {
	var order []string
	stubRunCommandVM(t, &order, nil)
	cfg := syncWorkspaceTestConfig(t)

	runContainerCommand = func(vmName string, cfg config.Config, networkName string, command []string, stdin io.Reader, stdout, stderr io.Writer) error {
		order = append(order, "run")
		return nil
	}

	err := RunCommand("bubble-testshell-0000000000000000", cfg, t.TempDir(), "", []string{"git", "status"}, WorkspaceNoSync)
	require.NoError(t, err)
	require.Equal(t, []string{"image", "guard", "run"}, order)
}

func TestRunCommand_NoSyncRefusesWhenSameDirSessionLive(t *testing.T) {
	var order []string
	stubRunCommandVM(t, &order, []string{"bubble-testshell-0000000000000000"})
	cfg := syncWorkspaceTestConfig(t)

	runContainerCommand = func(vmName string, cfg config.Config, networkName string, command []string, stdin io.Reader, stdout, stderr io.Writer) error {
		t.Fatal("two runs must not share one workspace concurrently")
		return nil
	}

	err := RunCommand("bubble-testshell-0000000000000000", cfg, t.TempDir(), "", []string{"git", "status"}, WorkspaceNoSync)
	require.Error(t, err)
	require.Contains(t, err.Error(), "already live in this directory")
	require.Contains(t, err.Error(), "label=bubble.session=bubble-testshell-0000000000000000")
}

func TestRunCommand_NoSyncIgnoresSessionsOfOtherProjects(t *testing.T) {
	var order []string
	stubRunCommandVM(t, &order, []string{"bubble-otherproj-ffffffffffffffff"})
	cfg := syncWorkspaceTestConfig(t)

	runContainerCommand = func(vmName string, cfg config.Config, networkName string, command []string, stdin io.Reader, stdout, stderr io.Writer) error {
		order = append(order, "run")
		return nil
	}

	require.NoError(t, RunCommand("bubble-testshell-0000000000000000", cfg, t.TempDir(), "", []string{"true"}, WorkspaceNoSync))
	require.Contains(t, order, "run")
}

func TestRunCommand_RefusesBeforeResyncWhenSameDirSessionLive(t *testing.T) {
	var order []string
	stubRunCommandVM(t, &order, []string{"bubble-testshell-0000000000000000"})
	cfg := syncWorkspaceTestConfig(t)

	runContainerCommand = func(vmName string, cfg config.Config, networkName string, command []string, stdin io.Reader, stdout, stderr io.Writer) error {
		t.Fatal("the command must not run when the resync was refused")
		return nil
	}

	err := RunCommand("bubble-testshell-0000000000000000", cfg, t.TempDir(), "", []string{"true"}, WorkspaceSync)
	require.Error(t, err)
	require.Contains(t, err.Error(), "already live in this directory")
	require.NotContains(t, order, "sync")
}

func TestRunCommand_PropagatesExitCodeSilently(t *testing.T) {
	var order []string
	stubRunCommandVM(t, &order, nil)
	cfg := syncWorkspaceTestConfig(t)

	runContainerCommand = func(vmName string, cfg config.Config, networkName string, command []string, stdin io.Reader, stdout, stderr io.Writer) error {
		return fakeExitError(9)
	}

	err := RunCommand("bubble-testshell-0000000000000000", cfg, t.TempDir(), "", []string{"false"}, WorkspaceSync)
	var silentErr *subprocess.SilentExitError
	require.True(t, errors.As(err, &silentErr))
	require.Equal(t, 9, silentErr.Code)
}

func TestRunCommand_WrapsNonExitError(t *testing.T) {
	var order []string
	stubRunCommandVM(t, &order, nil)
	cfg := syncWorkspaceTestConfig(t)

	runContainerCommand = func(vmName string, cfg config.Config, networkName string, command []string, stdin io.Reader, stdout, stderr io.Writer) error {
		return errors.New("limactl vanished")
	}

	err := RunCommand("bubble-testshell-0000000000000000", cfg, t.TempDir(), "", []string{"true"}, WorkspaceSync)
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to run command in sandbox")
}

func TestRunCommand_EmptyCommandErrorsBeforeTouchingVM(t *testing.T) {
	routeShellOutputToShellExec(t)
	origExec := runShellExec
	t.Cleanup(func() { runShellExec = origExec })
	runShellExec = func(name string, args ...string) ([]byte, error) {
		t.Fatal("an empty command must be rejected before any VM call")
		return nil, nil
	}

	err := RunCommand("bubble-testshell-0000000000000000", config.Config{}, t.TempDir(), "", nil, WorkspaceSync)
	require.Error(t, err)
	require.Contains(t, err.Error(), "no command given")
}

func TestRunCommand_NoSyncRefusesAnUnfinishedCopy(t *testing.T) {
	var order []string
	stubRunCommandVM(t, &order, nil)
	stubUnfinishedCopy(t, true)
	cfg := syncWorkspaceTestConfig(t)
	runContainerCommand = func(string, config.Config, string, []string, io.Reader, io.Writer, io.Writer) error {
		t.Fatal("must not run on a partial workspace")
		return nil
	}

	require.ErrorContains(t, RunCommand("bubble-testshell-0000000000000000", cfg, t.TempDir(), "", []string{"true"}, WorkspaceNoSync), "did not finish")
}

func TestRunCommand_ResumesAPopulatedWorkspace(t *testing.T) {
	var order []string
	stubRunCommandVM(t, &order, nil)
	origProbe, origRead := probeWorkspaceState, workspaceSyncSentinelPresent
	t.Cleanup(func() { probeWorkspaceState, workspaceSyncSentinelPresent = origProbe, origRead })
	probeWorkspaceState = func(string, config.Config, string) (workspaceState, error) { return workspacePopulated, nil }
	workspaceSyncSentinelPresent = func(string, config.Config) (bool, error) { return true, nil }
	cfg := syncWorkspaceTestConfig(t)
	runContainerCommand = func(string, config.Config, string, []string, io.Reader, io.Writer, io.Writer) error {
		order = append(order, "run")
		return nil
	}

	require.NoError(t, RunCommand("bubble-testshell-0000000000000000", cfg, t.TempDir(), "", []string{"true"}, WorkspaceResume))
	require.NotContains(t, order, "sync")
	require.Equal(t, "run", order[len(order)-1])
}

func TestReimportWorkspace_RefusesOverLiveWork(t *testing.T) {
	cfg := syncWorkspaceTestConfig(t)
	orig := livenessPredicates
	t.Cleanup(func() { livenessPredicates = orig })
	origPush := runRsyncPush
	t.Cleanup(func() { runRsyncPush = origPush })
	runRsyncPush = func(...string) ([]byte, error) {
		t.Fatal("must not copy over live work")
		return nil, nil
	}
	for i := range orig {
		only := append(orig[:0:0], orig...)
		for j := range only {
			live := i == j
			only[j].live = func(string, config.Config) (bool, error) { return live, nil }
		}
		livenessPredicates = only
		require.EqualError(t, reimportWorkspace(cfg.Name, cfg, t.TempDir()), syncRefusalPrefix+orig[i].catchUpRemedy)
	}
}
