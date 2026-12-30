package vm

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"bubble/internal/config"
	"bubble/internal/subprocess"
)

const buildLockFileName = "build.lock"
const unfinishedBuildFileName = "image-build-unfinished"

var buildLockTimeout = 40 * time.Minute
var buildLockNotice = 2 * time.Second

const stopLeftoverBuildScript = `dir=$1
for _ in $(seq 100); do
  left=
  for pid in $(pgrep -f -- "$dir"); do
    args=$(tr '\0' '\n' 2>/dev/null < "/proc/$pid/cmdline") || continue
    printf '%s\n' "$args" | grep -qxF -- build || continue
    printf '%s\n' "$args" | grep -qxF -e "$dir" -e "--local=context=$dir" || continue
    left="$left $pid"
    kill -KILL "$pid" 2>/dev/null
  done
  [ -n "$left" ] || exit 0
  sleep 0.1
done
echo "still running:$left" >&2
exit 1`

var stopLeftoverBuild = func(vmName, contextDir string) error {
	out, err := runShellExec(vmName, "sudo", "sh", "-c", stopLeftoverBuildScript, "bubble-stop-build", contextDir)
	if err != nil {
		return subprocess.WrapExitError("Failed to make sure that no earlier image build is still running", out, err)
	}
	return nil
}

func unfinishedBuildPath(cfg config.Config) string {
	return filepath.Join(cfg.SandboxDir, unfinishedBuildFileName)
}

func markBuildUnfinished(cfg config.Config) error {
	if err := os.MkdirAll(cfg.SandboxDir, 0o755); err != nil {
		return fmt.Errorf("bubble: error: could not record the start of the image build: %w", err)
	}
	if err := os.WriteFile(unfinishedBuildPath(cfg), nil, 0o644); err != nil {
		return fmt.Errorf("bubble: error: could not record the start of the image build: %w", err)
	}
	return nil
}

func markBuildFinished(cfg config.Config) error {
	if err := os.Remove(unfinishedBuildPath(cfg)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("bubble: error: could not record the end of the image build: %w", err)
	}
	return nil
}

func buildUnfinished(cfg config.Config) (bool, error) {
	_, err := os.Stat(unfinishedBuildPath(cfg))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func acquireBuildLock(cfg config.Config) (release func(), waited bool, err error) {
	if err := os.MkdirAll(cfg.SandboxDir, 0o755); err != nil {
		return nil, false, fmt.Errorf("bubble: error: could not create sandbox directory %q: %w", cfg.SandboxDir, err)
	}
	path := filepath.Join(cfg.SandboxDir, buildLockFileName)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, false, fmt.Errorf("bubble: error: could not open image build lock file %q: %w", path, err)
	}
	started := time.Now()
	announced := false
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { _ = f.Close() }, waited, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, false, fmt.Errorf("bubble: error: could not acquire image build lock %q: %w", path, err)
		}
		waited = true
		since := time.Since(started)
		if since > buildLockTimeout {
			f.Close()
			return nil, true, fmt.Errorf("bubble: error: another bubble command has been building this project's sandbox image for more than %s (lock held on %q). If it is stuck, stop it and run this again", buildLockTimeout, path)
		}
		if !announced && since > buildLockNotice {
			announced = true
			fmt.Fprintln(warnSink, "bubble: waiting for another bubble command that is building this project's sandbox image (Ctrl-C to stop waiting)...")
		}
		time.Sleep(workspaceLockPoll)
	}
}
