package vm

import (
	"io"
	"strings"
	"testing"
	"time"

	"bubble/internal/config"

	"github.com/stretchr/testify/require"
)

const lockTestVM = "bubble-testshell-0000000000000000"

func requireInUse(t *testing.T, cfg config.Config) {
	t.Helper()
	_, err := acquireExclusiveSession(cfg)
	require.ErrorIs(t, err, errWorkspaceInUse)
}

func requireCanJoin(t *testing.T, cfg config.Config) {
	t.Helper()
	other, err := joinSession(cfg, io.Discard)
	require.NoError(t, err)
	other.release()
}

func TestSessionLock_SessionsShareAndKeepOthersOut(t *testing.T) {
	cfg := syncWorkspaceTestConfig(t)
	first, err := joinSession(cfg, io.Discard)
	require.NoError(t, err)
	second, err := joinSession(cfg, io.Discard)
	require.NoError(t, err)
	first.release()
	requireInUse(t, cfg)
	second.release()

	alone, err := acquireExclusiveSession(cfg)
	require.NoError(t, err)
	requireInUse(t, cfg)
	require.NoError(t, alone.share())
	requireCanJoin(t, cfg)
	requireInUse(t, cfg)
	alone.release()
}

func TestSessionLock_JoinWaitsForPreparation(t *testing.T) {
	shrinkWorkspaceLockTiming(t)
	cfg := syncWorkspaceTestConfig(t)
	alone, err := acquireExclusiveSession(cfg)
	require.NoError(t, err)

	origNotice := sessionWaitNotice
	t.Cleanup(func() { sessionWaitNotice = origNotice })
	sessionWaitNotice = 20 * time.Millisecond
	var notices strings.Builder
	_, err = joinSession(cfg, &notices)
	require.ErrorContains(t, err, "still preparing")
	require.Equal(t, 1, strings.Count(notices.String(), "waiting for"))

	workspaceLockTimeout = 10 * time.Second
	time.AfterFunc(50*time.Millisecond, alone.release)
	requireCanJoin(t, cfg)
}

func TestSessionLock_IsProjectScoped(t *testing.T) {
	a, b := config.Config{SandboxDir: t.TempDir()}, config.Config{SandboxDir: t.TempDir()}
	held, err := acquireExclusiveSession(a)
	require.NoError(t, err)
	defer held.release()
	other, err := acquireExclusiveSession(b)
	require.NoError(t, err)
	other.release()
}

func TestRunCommand_RefusesWhileASessionIsOpening(t *testing.T) {
	for _, mode := range []WorkspaceMode{WorkspaceResume, WorkspaceSync, WorkspaceNoSync} {
		var order []string
		stubRunCommandVM(t, &order, nil)
		cfg := syncWorkspaceTestConfig(t)
		opening, err := joinSession(cfg, io.Discard)
		require.NoError(t, err)
		err = RunCommand(lockTestVM, cfg, t.TempDir(), "", []string{"true"}, mode)
		opening.release()
		require.EqualError(t, err, runRefusal)
		require.Equal(t, []string{"image"}, order)
	}
}

func TestRunCommand_HoldsTheWorkspaceAloneOnlyWhilePreparing(t *testing.T) {
	shrinkWorkspaceLockTiming(t)
	var order []string
	stubRunCommandVM(t, &order, nil)
	cfg := syncWorkspaceTestConfig(t)
	runRsyncPush = func(...string) ([]byte, error) {
		_, err := joinSession(cfg, io.Discard)
		require.ErrorContains(t, err, "still preparing", "a session must not open on a workspace that is being replaced")
		return []byte("ok"), nil
	}
	ran := false
	runContainerCommand = func(string, config.Config, string, []string, io.Reader, io.Writer, io.Writer) error {
		ran = true
		requireInUse(t, cfg)
		requireCanJoin(t, cfg)
		return nil
	}
	require.NoError(t, RunCommand(lockTestVM, cfg, t.TempDir(), "", []string{"true"}, WorkspaceSync))
	require.True(t, ran)
	after, err := acquireExclusiveSession(cfg)
	require.NoError(t, err, "a finished run must let the next one start")
	after.release()
}

func TestResetWorkspace_RefusesWhileASessionIsOpening(t *testing.T) {
	for _, confirmed := range []bool{false, true} {
		cfg := syncWorkspaceTestConfig(t)
		stubResetLiveSessions(t, nil)
		stubResetVMCallsFatal(t, "reset must not touch the workspace of a session that is opening")
		opening, err := joinSession(cfg, io.Discard)
		require.NoError(t, err)
		err = ResetWorkspace(cfg.Name, cfg, t.TempDir(), confirmed)
		opening.release()
		require.EqualError(t, err, resetBusyRefusal)
	}
}

func TestEnterShell_HoldsTheWorkspaceUntilTheSessionEnds(t *testing.T) {
	routeShellOutputToShellExec(t)
	origShell, origExec := runContainerShell, runShellExec
	t.Cleanup(func() { runContainerShell, runShellExec = origShell, origExec })
	cfg := syncWorkspaceTestConfig(t)
	runShellExec = func(_ string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "echo $HOME"):
			return []byte("/home/testuser\n"), nil
		case strings.Contains(joined, "network inspect"):
			return []byte("no such object"), fakeExitError(1)
		}
		return []byte("ok"), nil
	}
	stubWorkspaceSyncPush(t)
	entered := false
	runContainerShell = func(string, config.Config, string, io.Reader, io.Writer, io.Writer) error {
		entered = true
		requireInUse(t, cfg)
		requireCanJoin(t, cfg)
		return nil
	}
	require.NoError(t, EnterShell(lockTestVM, cfg, t.TempDir(), ""))
	require.True(t, entered)
	after, err := acquireExclusiveSession(cfg)
	require.NoError(t, err)
	after.release()
}
