package vm

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"

	"bubble/internal/config"
)

const lockFileName = "ensure.lock"
const workspaceLockFileName = "workspace.lock"
const composeLockFileName = "compose.lock"

var workspaceLockTimeout = 2 * time.Minute
var workspaceLockPoll = 200 * time.Millisecond
var sharedLockTimeout = 2 * time.Hour
var sharedLockNotice = 2 * time.Second
var composeLockTimeout = time.Hour
var composeLockNotice = 2 * time.Second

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

	started := time.Now()
	announced := false
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, fmt.Errorf("bubble: error: could not acquire shared sandbox lock %q: %w", lockPath, err)
		}
		waited := time.Since(started)
		if waited > sharedLockTimeout {
			f.Close()
			return nil, fmt.Errorf("bubble: error: another bubble command has been setting up the shared VM for more than %s (lock held on %q). If it is stuck, stop it and run this again", sharedLockTimeout, lockPath)
		}
		if !announced && waited > sharedLockNotice {
			announced = true
			fmt.Fprintln(warnSink, "bubble: waiting for another bubble command that is setting up the shared VM (Ctrl-C to stop waiting)...")
		}
		time.Sleep(workspaceLockPoll)
	}

	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

func waitForLock(f *os.File, timeout, notice time.Duration, doing string) error {
	started := time.Now()
	announced := false
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return fmt.Errorf("bubble: error: could not acquire the lock %q: %w", f.Name(), err)
		}
		waited := time.Since(started)
		if waited > timeout {
			return fmt.Errorf("bubble: error: another bubble command has been %s for more than %s (lock held on %q). If it is stuck, stop it and run this again", doing, timeout, f.Name())
		}
		if !announced && waited > notice {
			announced = true
			fmt.Fprintf(warnSink, "bubble: waiting for another bubble command that is %s (Ctrl-C to stop waiting)...\n", doing)
		}
		time.Sleep(workspaceLockPoll)
	}
}

func acquireComposeLock(cfg config.Config) (release func(), err error) {
	if err := os.MkdirAll(cfg.SandboxDir, 0o755); err != nil {
		return nil, fmt.Errorf("bubble: error: could not create sandbox directory %q: %w", cfg.SandboxDir, err)
	}
	path := filepath.Join(cfg.SandboxDir, composeLockFileName)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("bubble: error: could not open compose lock file %q: %w", path, err)
	}
	if err := waitForLock(f, composeLockTimeout, composeLockNotice, "starting, stopping or restarting this project's compose stack"); err != nil {
		f.Close()
		return nil, err
	}
	return func() { _ = f.Close() }, nil
}

type workspaceLockedError struct{ path string }

func (e *workspaceLockedError) Error() string {
	return fmt.Sprintf("bubble: error: another bubble process is copying into or exporting from this project's sandbox workspace (lock held on %q) — wait for it to finish and try again", e.path)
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
			return nil, &workspaceLockedError{lockPath}
		}
		time.Sleep(workspaceLockPoll)
	}
}

type workspaceLock struct {
	sandboxDir string
	held       *atomic.Bool
}

func (l workspaceLock) heldFor(sandboxDir string) bool {
	return l.held != nil && l.held.Load() && l.sandboxDir != "" && l.sandboxDir == sandboxDir
}

func withWorkspaceLock(cfg config.Config, fn func(workspaceLock) error) error {
	release, err := acquireWorkspaceLock(cfg.SandboxDir)
	if err != nil {
		return err
	}
	held := new(atomic.Bool)
	held.Store(true)
	defer func() {
		held.Store(false)
		release()
	}()
	return fn(workspaceLock{sandboxDir: cfg.SandboxDir, held: held})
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
