package vm

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestListLiveSessionsParsesLabels(t *testing.T) {
	restoreEnsureVars(t)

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
	origDestroy := runDestroy
	t.Cleanup(func() { runDestroy = origDestroy })

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("proj-a\n"), nil
	}
	destroyCalls := 0
	runDestroy = func(name string) ([]byte, error) {
		destroyCalls++
		return nil, nil
	}

	err := DestroyShared(true)
	require.Error(t, err)
	require.Contains(t, err.Error(), "proj-a")
	require.Equal(t, 0, destroyCalls, "must not destroy the shared VM while a session is live (R9)")
}

func TestDestroySharedClearConfirmedDeletesOnce(t *testing.T) {
	restoreEnsureVars(t)
	origDestroy := runDestroy
	t.Cleanup(func() { runDestroy = origDestroy })

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("\n"), nil
	}
	var destroyed []string
	runDestroy = func(name string) ([]byte, error) {
		destroyed = append(destroyed, name)
		return nil, nil
	}

	err := DestroyShared(true)
	require.NoError(t, err)
	require.Equal(t, []string{SharedVMName}, destroyed)
}

func TestDestroySharedNeverTargetsPerProject(t *testing.T) {
	restoreEnsureVars(t)
	origDestroy := runDestroy
	t.Cleanup(func() { runDestroy = origDestroy })

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte(""), nil
	}
	runDestroy = func(name string) ([]byte, error) {
		require.Equal(t, SharedVMName, name, "shared destroy must only ever target the shared VM")
		return nil, nil
	}

	require.NoError(t, DestroyShared(true))
}
