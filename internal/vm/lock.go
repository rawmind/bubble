package vm

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"bubble/internal/config"
)

const lockFileName = "ensure.lock"

func acquireSharedLock() (release func(), err error) {
	base, err := config.BaseDir()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(base, "sandboxes", "shared")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("bubble: error: could not create shared sandbox directory %q: %w", dir, err)
	}

	lockPath := filepath.Join(dir, lockFileName)
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("bubble: error: could not open shared sandbox lock file %q: %w", lockPath, err)
	}

	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, fmt.Errorf("bubble: error: could not acquire shared sandbox lock %q: %w", lockPath, err)
	}

	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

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
