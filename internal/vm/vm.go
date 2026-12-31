package vm

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"bubble/internal/config"
	"bubble/internal/preset"
	"bubble/internal/subprocess"
)

const createStartTimeout = "45m"
const resumeStartTimeout = "30m"

func openTruncLog(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

var ErrVMNotAnswering = errors.New("the sandbox VM does not answer")

func stuckVMHelp(name string) string {
	scope := "everything running in it, including open sessions"
	if name == SharedVMName {
		scope = "everything running in it, for every project that uses the shared VM"
	}
	return fmt.Sprintf("If it is only busy, or the Mac just woke up, try again first. To restart it, run `limactl stop --force %s`, then run bubble again. That ends %s. Saved workspace files and the agent login stay, but files written in the last seconds may be lost", name, scope)
}

func unexpectedStateError(name, status string) error {
	if status == "Broken" {
		return fmt.Errorf("bubble: error: Lima reports sandbox VM %q as broken. `limactl list %s` shows the reason; a timeout there means the VM is stuck. %s", name, name, stuckVMHelp(name))
	}
	return fmt.Errorf("bubble: error: unexpected VM state %q for sandbox %q — inspect manually with `limactl list %s --json`", status, name, name)
}

func recoveryHintError(name string) error {
	return fmt.Errorf("bubble: error: sandbox %q exists but setup did not finish — run `limactl delete %s` to remove it, then re-run bubble shell", name, name)
}

func noAutoCreateError(name string) error {
	return fmt.Errorf("bubble: error: no sandbox found for this project %q — run `bubble shell` first", name)
}

const sentinelCheckScript = `if [ -f "` + guestSentinelPath + `" ]; then echo present; else echo absent; fi`

func checkSentinel(name string) (bool, error) {
	sink, after, limit := warnSink, vmAnswerNotice, vmAnswerTimeout
	notice := time.AfterFunc(after, func() {
		fmt.Fprintf(sink, "bubble: sandbox VM %s has not answered for %s, still waiting (up to %s)...\n", name, after, limit)
	})
	out, err := answerFromVM(name, "sh", "-c", sentinelCheckScript)
	notice.Stop()
	if errors.Is(err, ErrVMNotAnswering) {
		return false, fmt.Errorf("bubble: error: %w", err)
	}
	if err != nil {
		return false, subprocess.WrapExitError("Failed to check sandbox setup status", out, err)
	}

	switch strings.TrimSpace(string(out)) {
	case "present":
		return true, nil
	case "absent":
		return false, nil
	default:
		return false, fmt.Errorf("bubble: error: unexpected sandbox setup-status output %q", strings.TrimSpace(string(out)))
	}
}

func Ensure(name string, cfg config.Config) error {
	return ensure(name, cfg, true)
}

func ensure(name string, cfg config.Config, announceSelection bool) error {
	var hostFiles []preset.HostFile
	if announceSelection {
		var err error
		if hostFiles, err = preset.HostFiles(cfg.Presets); err != nil {
			return err
		}
	}

	shared := cfg.IsShared(name)
	if shared {
		releaseShared, err := acquireSharedLock()
		if err != nil {
			return err
		}
		defer releaseShared()
	}

	release, err := acquireSandboxLock(cfg.SandboxDir)
	if err != nil {
		return err
	}
	defer release()

	state, status, err := detectState(name)
	if err != nil {
		return err
	}

	switch state {
	case stateUnexpected:
		return unexpectedStateError(name, status)

	case stateNonexistent:
		cpus, memGiB, err := sandboxResources()
		if err != nil {
			return err
		}

		yamlDoc, err := buildLimaConfig(cpus, memGiB, provisionScript, shared)
		if err != nil {
			return err
		}

		setupLog, err := openTruncLog(cfg.SetupLogPath())
		if err != nil {
			return fmt.Errorf("bubble: error: could not open setup log %s: %w", cfg.SetupLogPath(), err)
		}
		defer setupLog.Close()

		setupSink = io.MultiWriter(os.Stderr, setupLog)
		defer func() { setupSink = nil }()

		fmt.Fprintf(os.Stderr, "bubble: creating and provisioning sandbox VM (first run installs gVisor — downloads ~160 MB and can take several minutes on a slow network; live progress below, full log at %s)...\n", cfg.SetupLogPath())

		if out, err := runCreate(name, yamlDoc); err != nil {
			return subprocess.WrapExitError(fmt.Sprintf("Failed to create VM (partial log: %s)", cfg.SetupLogPath()), out, err)
		}
		if out, err := runStart(name, createStartTimeout); err != nil {
			return subprocess.WrapExitError(fmt.Sprintf("Failed to start VM (partial log: %s)", cfg.SetupLogPath()), out, err)
		}

	case stateStopped:
		if out, err := runStart(name, resumeStartTimeout); err != nil {
			return subprocess.WrapExitError("Failed to start VM", out, err)
		}
		restoreComposePaths(name)

	case stateRunning:
	}

	if err := ensureRunningAndReady(name, cfg, true, announceSelection); err != nil {
		return err
	}
	return copyPresetFiles(name, cfg, hostFiles)
}

func EnsureForObserver(name string, cfg config.Config) error {
	return ensure(name, hydrateFromMarker(cfg), false)
}

func EnsureExisting(name string, cfg config.Config) error {
	if cfg.IsShared(name) {
		releaseShared, err := acquireSharedLock()
		if err != nil {
			return err
		}
		defer releaseShared()
	}

	release, err := acquireSandboxLock(cfg.SandboxDir)
	if err != nil {
		return err
	}
	defer release()

	state, status, err := detectState(name)
	if err != nil {
		return err
	}

	switch state {
	case stateNonexistent:
		return noAutoCreateError(name)

	case stateUnexpected:
		return unexpectedStateError(name, status)

	case stateStopped:
		if out, err := runStart(name, resumeStartTimeout); err != nil {
			return subprocess.WrapExitError("Failed to start VM", out, err)
		}
		restoreComposePaths(name)

	case stateRunning:
	}

	return ensureRunningAndReady(name, cfg, false, false)
}

func ensureRunningAndReady(name string, cfg config.Config, rebuildStale, announceSelection bool) error {
	ready, err := checkSentinel(name)
	if err != nil {
		return err
	}
	if !ready {
		return recoveryHintError(name)
	}

	if rebuildStale {
		current, err := imageMarkerIsCurrent(name, cfg)
		if err != nil {
			return fmt.Errorf("bubble: error: could not check image-built marker: %w", err)
		}
		if !current {
			release, err := acquireBuildLock(cfg)
			if err != nil {
				return err
			}
			defer release()
			if current, err = imageMarkerIsCurrent(name, cfg); err != nil {
				return fmt.Errorf("bubble: error: could not check image-built marker: %w", err)
			}
		}
		if !current {
			// The marker read MUST happen here, before buildImage overwrites it
			fmt.Fprintln(os.Stderr, imageNotice(cfg, announceSelection))
			if err := buildImage(name, cfg); err != nil {
				return err
			}
		}
	}

	if err := ensureCredentialPaths(name, cfg); err != nil {
		return err
	}

	return nil
}

const sharedCredentialsNotice = "bubble: warning: in the shared VM this project now keeps its agent credentials in its own per-project location, so no other project can read them. " +
	"The agent will ask you to log in once for this project even if another project in the shared VM is already logged in. " +
	"This is a one-time setup step, not a login failure."

func sharedCredentialsNoticeDue(name string, cfg config.Config) bool {
	if !cfg.IsShared(name) || len(cfg.Presets) == 0 {
		return false
	}
	_, err := os.Stat(cfg.SharedCredentialsMarkerPath())
	return errors.Is(err, os.ErrNotExist)
}

func ensureCredentialPaths(name string, cfg config.Config) error {
	mountSet, err := MountSetFor(name, cfg)
	if err != nil {
		return err
	}

	if len(mountSet.Files) == 0 && len(mountSet.Directories) == 0 {
		return nil
	}

	noticeDue := sharedCredentialsNoticeDue(name, cfg)
	if noticeDue {
		fmt.Fprintln(os.Stderr, sharedCredentialsNotice)
	}

	if out, err := runShellExec(name, "sudo", "sh", "-c", mountSet.ToScript()); err != nil {
		return subprocess.WrapExitError("Failed to prepare sandbox credential paths", out, err)
	}
	if noticeDue {
		if err := writeSharedCredentialsMarker(cfg); err != nil {
			slog.Warn("could not record shared-credential notice sentinel", "err", err)
		}
	}
	return nil
}

func writeSharedCredentialsMarker(cfg config.Config) error {
	if err := os.MkdirAll(cfg.SandboxDir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(cfg.SharedCredentialsMarkerPath(), []byte("1\n"), 0o644)
}

func DestroyVM(name string) error {
	stopBestEffort(name)
	if out, err := runDestroy(name); err != nil {
		return subprocess.WrapExitError("Failed to destroy VM", out, err)
	}
	return removeVMConfigEntities(name)
}

// DestroyLeftoverVM deletes a per-project VM that the project no longer uses
// and keeps the project's files: they belong to its sandbox in the shared VM,
// and session.lock must survive while a session there holds it.
func DestroyLeftoverVM(name string) error {
	stopBestEffort(name)
	if out, err := runDestroy(name); err != nil {
		return subprocess.WrapExitError("Failed to destroy VM", out, err)
	}
	return nil
}

func removeVMConfigEntities(name string) error {
	cfg, err := config.New(name)
	if err != nil {
		return err
	}
	for _, dir := range []string{cfg.SandboxDir, cfg.OutputDir()} {
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("bubble: error: could not remove %q: %w", dir, err)
		}
	}
	return nil
}

func resolveGuestHome(name string) (string, error) {
	stdout, stderr, err := runShellOutput(name, "sh", "-c", "echo $HOME")
	if err != nil {
		return "", subprocess.WrapExitError("Failed to resolve sandbox home directory", stderr, err)
	}
	home := lastOutputToken(stdout)
	if !strings.HasPrefix(home, "/") {
		return "", fmt.Errorf("bubble: error: the sandbox reported a home directory that is not an absolute path: %q", home)
	}
	return home, nil
}
