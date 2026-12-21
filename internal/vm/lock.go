package vm

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"bubble/internal/config"
)

const lockFileName = "ensure.lock"
const workspaceLockFileName = "workspace.lock"

var workspaceLockTimeout = 2 * time.Minute
var workspaceLockPoll = 200 * time.Millisecond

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

func acquireWorkspaceLock(sandboxDir string) (release func(), err error) {
	if err := os.MkdirAll(sandboxDir, 0o755); err != nil {
		return nil, fmt.Errorf("bubble: error: could not create sandbox directory %q: %w", sandboxDir, err)
	}

	lockPath := filepath.Join(sandboxDir, workspaceLockFileName)
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("bubble: error: could not open sandbox workspace lock file %q: %w", lockPath, err)
	}

	deadline := time.Now().Add(workspaceLockTimeout)
	for {
		flockErr := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if flockErr == nil {
			return func() {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				_ = f.Close()
			}, nil
		}
		if !errors.Is(flockErr, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, fmt.Errorf("bubble: error: could not acquire sandbox workspace lock %q: %w", lockPath, flockErr)
		}
		if time.Now().After(deadline) {
			f.Close()
			return nil, fmt.Errorf("bubble: error: another bubble process is copying into or exporting from this project's sandbox workspace (lock held on %q) — wait for it to finish and try again", lockPath)
		}
		time.Sleep(workspaceLockPoll)
	}
}

func withWorkspaceLock(cfg config.Config, fn func() error) error {
	release, err := acquireWorkspaceLock(cfg.SandboxDir)
	if err != nil {
		return err
	}
	defer release()
	return fn()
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
