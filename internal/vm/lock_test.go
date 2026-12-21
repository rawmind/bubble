package vm

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func shrinkWorkspaceLockTiming(t *testing.T) {
	t.Helper()
	origTimeout := workspaceLockTimeout
	origPoll := workspaceLockPoll
	t.Cleanup(func() {
		workspaceLockTimeout = origTimeout
		workspaceLockPoll = origPoll
	})
	workspaceLockTimeout = 300 * time.Millisecond
	workspaceLockPoll = 5 * time.Millisecond
}

func TestAcquireWorkspaceLock_SecondHolderWaitsThenFails(t *testing.T) {
	shrinkWorkspaceLockTiming(t)

	sandboxDir := t.TempDir()
	lockPath := filepath.Join(sandboxDir, workspaceLockFileName)

	release, err := acquireWorkspaceLock(sandboxDir)
	require.NoError(t, err)

	start := time.Now()
	secondRelease, err := acquireWorkspaceLock(sandboxDir)
	waited := time.Since(start)

	require.Error(t, err, "two processes must never run two deleting copies into one workspace")
	require.Nil(t, secondRelease)
	require.GreaterOrEqual(t, waited, workspaceLockTimeout,
		"the second holder must wait for the first rather than fail immediately — a first-run populate can take minutes")
	require.Less(t, waited, 10*time.Second,
		"the wait must be bounded; an unbounded block on the interactive entry path is an indefinite hang")
	require.Contains(t, err.Error(), lockPath,
		"the operator needs the lock path to see which sandbox is busy")

	release()

	afterRelease, err := acquireWorkspaceLock(sandboxDir)
	require.NoError(t, err, "the lock must be available again once the first holder releases")
	afterRelease()
}

func TestAcquireWorkspaceLock_IsProjectScoped(t *testing.T) {
	shrinkWorkspaceLockTiming(t)

	projectA := t.TempDir()
	projectB := t.TempDir()

	releaseA, err := acquireWorkspaceLock(projectA)
	require.NoError(t, err)
	defer releaseA()

	releaseB, err := acquireWorkspaceLock(projectB)
	require.NoError(t, err,
		"the lock is keyed on this project's sandbox directory, so a sibling project bound to the same shared VM must never be blocked by it")
	defer releaseB()
}

func TestAcquireWorkspaceLock_UsesItsOwnLockFile(t *testing.T) {
	require.NotEqual(t, lockFileName, workspaceLockFileName,
		"reusing the non-blocking VM-setup lock would make two concurrent bubble shell invocations hard-fail")
}
