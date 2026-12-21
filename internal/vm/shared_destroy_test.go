package vm

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
)

func isolateBubbleHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	return filepath.Join(home, ".config", "bubble")
}

func stubStopDestroy(t *testing.T) *[]string {
	t.Helper()
	origStop := runStop
	origDestroy := runDestroy
	t.Cleanup(func() { runStop, runDestroy = origStop, origDestroy })
	var calls []string
	runStop = func(name string) ([]byte, error) {
		calls = append(calls, "stop:"+name)
		return nil, nil
	}
	runDestroy = func(name string) ([]byte, error) {
		calls = append(calls, "delete:"+name)
		return nil, nil
	}
	return &calls
}

func TestListLiveSessionsParsesLabels(t *testing.T) {
	restoreEnsureVars(t)
	isolateBubbleHome(t)

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("proj-a\nproj-b\n\n"), nil
	}
	sessions, err := ListLiveSessions(SharedVMName)
	require.NoError(t, err)
	require.Equal(t, []string{"proj-a", "proj-b"}, sessions)

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte(""), nil
	}
	empty, err := ListLiveSessions(SharedVMName)
	require.NoError(t, err)
	require.Empty(t, empty)
}

func TestDestroySharedRefusesLiveSession(t *testing.T) {
	restoreEnsureVars(t)
	isolateBubbleHome(t)
	calls := stubStopDestroy(t)

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("proj-a\n"), nil
	}

	err := DestroyShared(true)
	require.Error(t, err)
	require.Contains(t, err.Error(), "proj-a")
	require.Empty(t, *calls, "must not stop or destroy the shared VM while a session is live (R9)")
}

func TestDestroySharedClearConfirmedStopsThenDeletesOnce(t *testing.T) {
	restoreEnsureVars(t)
	isolateBubbleHome(t)
	calls := stubStopDestroy(t)

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("\n"), nil
	}

	err := DestroyShared(true)
	require.NoError(t, err)
	require.Equal(t, []string{"stop:" + SharedVMName, "delete:" + SharedVMName}, *calls,
		"shared destroy must stop the VM (terminating the hostagent) before deleting it")
}

func TestDestroySharedNeverTargetsPerProject(t *testing.T) {
	restoreEnsureVars(t)
	isolateBubbleHome(t)
	origStop := runStop
	origDestroy := runDestroy
	t.Cleanup(func() { runStop, runDestroy = origStop, origDestroy })

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte(""), nil
	}
	runStop = func(name string) ([]byte, error) {
		require.Equal(t, SharedVMName, name, "shared stop must only ever target the shared VM")
		return nil, nil
	}
	runDestroy = func(name string) ([]byte, error) {
		require.Equal(t, SharedVMName, name, "shared destroy must only ever target the shared VM")
		return nil, nil
	}

	require.NoError(t, DestroyShared(true))
}

func TestDestroySharedToleratesStopError(t *testing.T) {
	restoreEnsureVars(t)
	isolateBubbleHome(t)
	origStop := runStop
	origDestroy := runDestroy
	t.Cleanup(func() { runStop, runDestroy = origStop, origDestroy })

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte(""), nil
	}
	runStop = func(name string) ([]byte, error) {
		return []byte("instance not found"), errors.New("limactl stop failed")
	}
	deleted := 0
	runDestroy = func(name string) ([]byte, error) {
		deleted++
		return nil, nil
	}

	require.NoError(t, DestroyShared(true), "a best-effort stop failure must never fail the destroy")
	require.Equal(t, 1, deleted, "delete must still run even when stop fails")
}

func TestDestroyVMStopsThenDeletes(t *testing.T) {
	restoreEnsureVars(t)
	isolateBubbleHome(t)
	calls := stubStopDestroy(t)

	require.NoError(t, DestroyVM("bubble-git-proj-abc"))
	require.Equal(t, []string{"stop:bubble-git-proj-abc", "delete:bubble-git-proj-abc"}, *calls,
		"per-project destroy must stop the VM before deleting it")
}

func TestDestroyVMToleratesStopError(t *testing.T) {
	restoreEnsureVars(t)
	isolateBubbleHome(t)
	origStop := runStop
	origDestroy := runDestroy
	t.Cleanup(func() { runStop, runDestroy = origStop, origDestroy })

	runStop = func(name string) ([]byte, error) {
		return nil, errors.New("already stopped")
	}
	deleted := 0
	runDestroy = func(name string) ([]byte, error) {
		deleted++
		return nil, nil
	}

	require.NoError(t, DestroyVM("bubble-git-proj-abc"), "a best-effort stop failure must never fail the destroy")
	require.Equal(t, 1, deleted, "delete must still run even when stop fails")
}

func seedVMConfigEntities(t *testing.T, base, name string) (sandboxDir, outputDir string) {
	t.Helper()
	sandboxDir = filepath.Join(base, "sandboxes", name)
	outputDir = filepath.Join(base, "output", name)
	require.NoError(t, os.MkdirAll(sandboxDir, 0o755))
	require.NoError(t, os.MkdirAll(outputDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(sandboxDir, "binding.json"), []byte("{}"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(outputDir, "changes.patch"), []byte("diff"), 0o644))
	return sandboxDir, outputDir
}

func TestDestroyVMRemovesConfigEntities(t *testing.T) {
	restoreEnsureVars(t)
	base := isolateBubbleHome(t)
	stubStopDestroy(t)

	name := "bubble-git-proj-abc"
	sandboxDir, outputDir := seedVMConfigEntities(t, base, name)
	keptSandbox, keptOutput := seedVMConfigEntities(t, base, "bubble-git-other-def")

	require.NoError(t, DestroyVM(name))

	require.NoDirExists(t, sandboxDir, "destroy must remove the VM's sandbox dir")
	require.NoDirExists(t, outputDir, "destroy must remove the VM's export/output dir")
	require.DirExists(t, keptSandbox, "destroy must not touch another VM's sandbox dir")
	require.DirExists(t, keptOutput, "destroy must not touch another VM's output dir")
}

func TestDestroySharedRemovesConfigEntities(t *testing.T) {
	restoreEnsureVars(t)
	base := isolateBubbleHome(t)
	stubStopDestroy(t)

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte(""), nil
	}

	sandboxDir, outputDir := seedVMConfigEntities(t, base, SharedVMName)
	keptSandbox, _ := seedVMConfigEntities(t, base, "bubble-git-proj-abc")

	require.NoError(t, DestroyShared(true))

	require.NoDirExists(t, sandboxDir, "shared destroy must remove the shared VM's sandbox dir")
	require.NoDirExists(t, outputDir, "shared destroy must remove the shared VM's output dir")
	require.DirExists(t, keptSandbox, "shared destroy must not touch per-project sandbox dirs")
}

func TestDestroyVMSucceedsWhenConfigEntitiesAbsent(t *testing.T) {
	restoreEnsureVars(t)
	isolateBubbleHome(t)
	stubStopDestroy(t)

	require.NoError(t, DestroyVM("bubble-git-never-created"), "cleanup must be idempotent")
}

func TestDestroyLeftoverVM_KeepsTheProjectFiles(t *testing.T) {
	restoreEnsureVars(t)
	isolateBubbleHome(t)
	calls := stubStopDestroy(t)
	cfg := syncWorkspaceTestConfig(t)
	cfg, err := config.New(cfg.Name)
	require.NoError(t, err)
	held, err := joinSession(cfg, io.Discard)
	require.NoError(t, err)
	defer held.release()
	require.NoError(t, os.MkdirAll(cfg.OutputDir(), 0o755))
	require.NoError(t, os.WriteFile(cfg.PatchFilePath(), []byte("patch"), 0o644))

	require.NoError(t, DestroyLeftoverVM(cfg.Name))

	require.Equal(t, []string{"stop:" + cfg.Name, "delete:" + cfg.Name}, *calls)
	require.FileExists(t, cfg.PatchFilePath())
	require.FileExists(t, filepath.Join(cfg.SandboxDir, sessionLockFileName))
	_, err = acquireExclusiveSession(cfg)
	require.Error(t, err, "the open session must still keep a reset out")
}
