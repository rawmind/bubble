package vm

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
)

func sharedTestConfig(t *testing.T, projectName string) config.Config {
	t.Helper()
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	cfg, err := config.New(projectName)
	require.NoError(t, err)
	return cfg
}

func TestSharedProvisionOnce(t *testing.T) {
	restoreEnsureVars(t)

	createCalls := 0
	runList = func(name string) ([]byte, error) { return nil, notFoundErr() }
	runCreate = func(name string, yamlDoc []byte) ([]byte, error) {
		createCalls++
		return nil, nil
	}
	runStart = func(name string, timeout string) ([]byte, error) { return nil, nil }
	runShellExec = alwaysSucceedShell
	runCopy = alwaysSucceedCopy

	cfg := sharedTestConfig(t, "bubble-firstproj-1111111111111111")
	require.NoError(t, Ensure(SharedVMName, cfg, testProjectDir))
	require.Equal(t, 1, createCalls, "first --shared with a nonexistent shared VM must create exactly once")

	startCalls := 0
	runList = func(name string) ([]byte, error) { return []byte(`{"name":"x","status":"Running"}`), nil }
	runStart = func(name string, timeout string) ([]byte, error) {
		startCalls++
		return nil, nil
	}

	cfg2, err := config.New("bubble-secondproj-2222222222222222")
	require.NoError(t, err)
	require.NoError(t, Ensure(SharedVMName, cfg2, testProjectDir))
	require.Equal(t, 1, createCalls, "a second project finding the shared VM Running must not create again (R2/R5)")
	require.Equal(t, 0, startCalls, "a second project finding the shared VM Running must not start it (non-disruptive)")
}

func TestSharedStoppedResumed(t *testing.T) {
	restoreEnsureVars(t)

	startCalls := 0
	runList = func(name string) ([]byte, error) { return []byte(`{"name":"x","status":"Stopped"}`), nil }
	runCreate = func(name string, yamlDoc []byte) ([]byte, error) {
		t.Fatal("runCreate must never be called when the shared VM is stopped (R10: resume, not re-create)")
		return nil, nil
	}
	runStart = func(name string, timeout string) ([]byte, error) {
		startCalls++
		require.Equal(t, resumeStartTimeout, timeout)
		return nil, nil
	}
	runShellExec = alwaysSucceedShell
	runCopy = alwaysSucceedCopy

	cfg := sharedTestConfig(t, "bubble-stoppedproj-3333333333333333")
	require.NoError(t, Ensure(SharedVMName, cfg, testProjectDir))
	require.Equal(t, 1, startCalls, "a stopped shared VM must be resumed exactly once")
}

func TestSharedStaleTargetExportErrors(t *testing.T) {
	restoreEnsureVars(t)

	runList = func(name string) ([]byte, error) { return nil, notFoundErr() }
	runCreate = func(name string, yamlDoc []byte) ([]byte, error) {
		t.Fatal("EnsureExisting must never create the shared VM")
		return nil, nil
	}
	runStart = func(name string, timeout string) ([]byte, error) {
		t.Fatal("EnsureExisting must never start a nonexistent shared VM")
		return nil, nil
	}
	runShellExec = func(name string, args ...string) ([]byte, error) {
		t.Fatal("EnsureExisting must never shell into a nonexistent shared VM")
		return nil, nil
	}

	cfg := sharedTestConfig(t, "bubble-exportproj-4444444444444444")
	err := EnsureExisting(SharedVMName, cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "bubble shell` first", "a missing shared target under EnsureExisting must return the run-bubble-shell-first error (R10)")
}

func TestSharedCreateRaceSingleVM(t *testing.T) {
	restoreEnsureVars(t)

	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)

	var mu sync.Mutex
	listCalls := 0
	runList = func(name string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		listCalls++
		if listCalls == 1 {
			return nil, notFoundErr()
		}
		return []byte(`{"name":"x","status":"Running"}`), nil
	}

	var createMu sync.Mutex
	createCalls := 0
	runCreate = func(name string, yamlDoc []byte) ([]byte, error) {
		createMu.Lock()
		createCalls++
		createMu.Unlock()
		return nil, nil
	}
	runStart = func(name string, timeout string) ([]byte, error) { return nil, nil }
	runShellExec = alwaysSucceedShell
	runCopy = alwaysSucceedCopy

	cfgA, err := config.New("bubble-raceA-aaaaaaaaaaaaaaaa")
	require.NoError(t, err)
	cfgB, err := config.New("bubble-raceB-bbbbbbbbbbbbbbbb")
	require.NoError(t, err)

	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(2)
	go func() { defer wg.Done(); errs[0] = Ensure(SharedVMName, cfgA, testProjectDir) }()
	go func() { defer wg.Done(); errs[1] = Ensure(SharedVMName, cfgB, testProjectDir) }()
	wg.Wait()

	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	require.Equal(t, 1, createCalls, "the blocking shared lock must serialize the create-race to exactly one provisioned VM (T-09-05)")
}
