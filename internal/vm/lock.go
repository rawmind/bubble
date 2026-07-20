package vm

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

const lockFileName = "ensure.lock"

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
