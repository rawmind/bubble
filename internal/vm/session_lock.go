package vm

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"bubble/internal/config"
)

const sessionLockFileName = "session.lock"

var sessionWaitNotice = 2 * time.Second

var errWorkspaceInUse = errors.New("workspace in use")

type sessionLock struct {
	file *os.File
	path string
}

func openSessionLock(cfg config.Config) (*sessionLock, error) {
	if err := os.MkdirAll(cfg.SandboxDir, 0o755); err != nil {
		return nil, fmt.Errorf("bubble: error: could not create sandbox directory %q: %w", cfg.SandboxDir, err)
	}
	path := filepath.Join(cfg.SandboxDir, sessionLockFileName)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("bubble: error: could not open sandbox session lock file %q: %w", path, err)
	}
	return &sessionLock{file: file, path: path}, nil
}

func (l *sessionLock) try(how int) error {
	err := syscall.Flock(int(l.file.Fd()), how|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return errWorkspaceInUse
	}
	if err != nil {
		return fmt.Errorf("bubble: error: could not acquire sandbox session lock %q: %w", l.path, err)
	}
	return nil
}

func (l *sessionLock) share() error { return l.try(syscall.LOCK_SH) }

func (l *sessionLock) release() { _ = l.file.Close() }

func acquireExclusiveSession(cfg config.Config) (*sessionLock, error) {
	lock, err := openSessionLock(cfg)
	if err != nil {
		return nil, err
	}
	if err := lock.try(syscall.LOCK_EX); err != nil {
		lock.release()
		return nil, err
	}
	return lock, nil
}

func joinSession(cfg config.Config, notices io.Writer) (*sessionLock, error) {
	lock, err := openSessionLock(cfg)
	if err != nil {
		return nil, err
	}
	started := time.Now()
	announced := false
	for {
		err := lock.share()
		if err == nil {
			return lock, nil
		}
		if !errors.Is(err, errWorkspaceInUse) {
			lock.release()
			return nil, err
		}
		waited := time.Since(started)
		if waited > workspaceLockTimeout {
			lock.release()
			return nil, fmt.Errorf("bubble: error: a `bubble run` or `bubble reset` is still preparing this project's sandbox workspace (lock held on %q) — wait for it to finish and try again", lock.path)
		}
		if !announced && waited > sessionWaitNotice {
			announced = true
			fmt.Fprintln(notices, "bubble: waiting for a `bubble run` or `bubble reset` that is preparing this project's sandbox workspace...")
		}
		time.Sleep(workspaceLockPoll)
	}
}
