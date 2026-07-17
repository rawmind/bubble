package vm

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// lockFileName is the advisory lock file created under a sandbox's
// SandboxDir to serialize concurrent Ensure invocations (WR-03). Nothing
// else prevented two concurrent `bubble shell` runs against the same
// project (e.g. two terminal tabs) from both observing the same VM state
// and racing each other into `limactl create`/`nerdctl build` for the
// same VM name.
const lockFileName = "ensure.lock"

// acquireSandboxLock takes a non-blocking advisory exclusive lock (flock)
// on a lock file under sandboxDir, returning a release func the caller
// must defer. If another process already holds the lock, it returns a
// clear "already in progress" error instead of letting a second concurrent
// Ensure invocation race into limactl/nerdctl and fail with a confusing
// low-level subprocess error.
func acquireSandboxLock(sandboxDir string) (release func(), err error) {
	if err := os.MkdirAll(sandboxDir, 0o755); err != nil {
		return nil, fmt.Errorf("bubble: error: could not create sandbox directory %q: %w", sandboxDir, err)
	}

	lockPath := filepath.Join(sandboxDir, lockFileName)
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("bubble: error: could not open sandbox lock file %q: %w", lockPath, err)
	}

	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("bubble: error: another bubble shell invocation is already setting up this sandbox (lock held on %q) — wait for it to finish and try again", lockPath)
	}

	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}
