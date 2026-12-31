package vm

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/network"
)

func TestComposeCommandsOfOneStackTakeTurns(t *testing.T) {
	origTimeout, origShell := composeLockTimeout, runShellExec
	t.Cleanup(func() { composeLockTimeout, runShellExec = origTimeout, origShell })
	runShellExec = func(_ string, args ...string) ([]byte, error) {
		t.Errorf("ran %v while another command changes the stack", args)
		return nil, nil
	}
	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
	stubComposeRsyncPush(t, cfg.Name, &[]string{})
	secureComposePaths = func(string, string, string, string, composeDoc) (safeComposePaths, error) {
		t.Error("prepared paths while another command changes the stack")
		return safeComposePaths{}, nil
	}

	release, err := acquireComposeLock(cfg)
	require.NoError(t, err)
	composeLockTimeout = 50 * time.Millisecond
	for name, run := range map[string]func() error{
		"down":    func() error { return ComposeDown(cfg.Name, cfg, "", "", false) },
		"restart": func() error { return ComposeRestart(cfg.Name, cfg, "", "") },
	} {
		require.ErrorContains(t, run(), "another bubble command has been starting, stopping or restarting", name)
	}

	other := cfg
	other.SandboxDir = t.TempDir()
	releaseOther, err := acquireComposeLock(other)
	require.NoError(t, err, "stacks of other projects do not wait")
	releaseOther()

	composeLockTimeout = time.Minute
	got := make(chan error, 1)
	go func() {
		again, err := acquireComposeLock(cfg)
		if err == nil {
			again()
		}
		got <- err
	}()
	select {
	case <-got:
		t.Fatal("the lock was given twice")
	case <-time.After(300 * time.Millisecond):
	}
	release()
	require.NoError(t, <-got)
}

func TestComposeUpHoldsTheLockUntilItsMountsAreChecked(t *testing.T) {
	routeShellOutputToShellExec(t)
	origTimeout, origShell, origSettle := composeLockTimeout, runShellExec, settleComposePaths
	t.Cleanup(func() { composeLockTimeout, runShellExec, settleComposePaths = origTimeout, origShell, origSettle })
	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
	var order, args []string
	runShellExec = composeFakeExec(t, &order, &args, nil, nil)
	stubComposeRsyncPush(t, cfg.Name, &order)
	loadComposeFile = func(string, config.Config, string, string) ([]byte, error) {
		return []byte("services: {web: {image: nginx}}\n"), nil
	}
	composeLockTimeout = 20 * time.Millisecond
	busy := func() {
		t.Helper()
		_, err := acquireComposeLock(cfg)
		require.ErrorContains(t, err, "another bubble command")
	}
	secured, settled := false, false
	secure := secureComposePaths
	secureComposePaths = func(vmName, proj, ws, file string, doc composeDoc) (safeComposePaths, error) {
		secured = true
		busy()
		return secure(vmName, proj, ws, file, doc)
	}
	settleComposePaths = func(string, string) error {
		settled = true
		busy()
		return nil
	}
	require.NoError(t, ComposeUp(cfg.Name, cfg, t.TempDir(), "compose.yaml", nil))
	require.True(t, secured && settled)
	release, err := acquireComposeLock(cfg)
	require.NoError(t, err)
	release()
}

func TestComposeCommandsStopLeftoversFirst(t *testing.T) {
	origStop, origShell := stopLeftoverCompose, runShellExec
	t.Cleanup(func() { stopLeftoverCompose, runShellExec = origStop, origShell })
	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
	stubComposeRsyncPush(t, cfg.Name, nil)
	routeShellOutputToShellExec(t)
	var order, args []string
	runShellExec = composeFakeExec(t, &order, &args, nil, nil)
	stopLeftoverCompose = func(_, proj string) error {
		require.Equal(t, network.ComposeProject(cfg.Name), proj)
		_, err := acquireComposeLockWithin(cfg, 20*time.Millisecond)
		require.ErrorContains(t, err, "another bubble command")
		return errors.New("still running")
	}
	for name, run := range map[string]func() error{
		"down":    func() error { return ComposeDown(cfg.Name, cfg, "", "", false) },
		"restart": func() error { return ComposeRestart(cfg.Name, cfg, "", "") },
		"up":      func() error { return ComposeUp(cfg.Name, cfg, t.TempDir(), "compose.yaml", nil) },
	} {
		require.EqualError(t, run(), "still running", name)
		require.NotContains(t, order, "compose", name)
	}
	release, err := acquireComposeLockWithin(cfg, 20*time.Millisecond)
	require.NoError(t, err, "a failed command must release the lock")
	release()
}

func acquireComposeLockWithin(cfg config.Config, limit time.Duration) (func(), error) {
	orig := composeLockTimeout
	defer func() { composeLockTimeout = orig }()
	composeLockTimeout = limit
	return acquireComposeLock(cfg)
}
