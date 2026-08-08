package vm

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"bubble/internal/config"
	"bubble/internal/subprocess"
)

const createStartTimeout = "45m"
const resumeStartTimeout = "30m"
const outputDirPerm = 0o744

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

func unexpectedStateError(name, status string) error {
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
	out, err := runShellExec(name, "sh", "-c", sentinelCheckScript)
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

func Ensure(name string, cfg config.Config, projectDir string) error {
	return ensure(name, cfg, projectDir, true)
}

// ensure is Ensure's body. announceSelection says whether the caller was in a
// position to express a `--preset` selection at all, and so whether a rebuild
// may be announced as a selection change — see EnsureForObserver (D-B).
func ensure(name string, cfg config.Config, projectDir string, announceSelection bool) error {
	shared := sharedMode(name, cfg)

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

		outputDir := cfg.OutputDir()
		if shared {
			outputDir = filepath.Join(cfg.BaseDir, "output")
		}

		if err := os.MkdirAll(outputDir, outputDirPerm); err != nil {
			return fmt.Errorf("bubble: error: could not create export output directory: %w", err)
		}
		if err := os.Chmod(outputDir, outputDirPerm); err != nil {
			return fmt.Errorf("bubble: error: could not set export output directory permissions: %w", err)
		}

		yamlDoc, err := buildLimaConfig(cpus, memGiB, provisionScript, projectDir, outputDir, shared)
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

	case stateRunning:

	}

	return ensureRunningAndReady(name, cfg, true, announceSelection)
}

// EnsureForObserver is Ensure for a command that needs the VM up but was never
// able to express a preset selection or a custom Dockerfile.
//
// `bubble compose up/down/logs/ps/restart` build their cfg from newConfig(name)
// alone — none of them registers a `--preset` or `-f` flag, so cfg.Presets and
// cfg.DockerfilePath are always empty there. Passing that cfg to Ensure makes
// imageMarkerIsCurrent, which by design recomputes from cfg VERBATIM, read a
// preset-built (or `-f`-built) marker as stale: compose then spends minutes
// rebuilding the sandbox to a BARE image, erases marker lines 3 and 4, and the
// next `bubble shell --preset ...` rebuilds it back. One rebuild per
// alternation, indefinitely, with no flag the user could pass to stop it.
//
// So these commands get the same hydrating view that `bubble status` gets
// (ImageMarkerIsCurrent in status.go): ask the marker what the image was
// actually built from, and check currency against that. An observer that never
// chose a selection must not be read as having chosen the empty one.
//
// This is deliberately a SEPARATE entry point rather than a hydrate inside
// ensureRunningAndReady: a preset-less `bubble shell` genuinely does choose the
// empty selection, and D-10 makes that a rebuild to bare on purpose. Hydrating
// unconditionally would erase that intentional break.
//
// It still rebuilds when the image is genuinely stale — a marker-version bump or
// an edited user preset file moves the hash under hydration too.
//
// The same distinction governs ANNOUNCEMENTS, which is why this path passes
// announceSelection=false (D-B). A rebuild notice that says "re-run this
// command with `--preset cursor-agent` added" is unfollowable advice for
// `bubble compose up` — compose has no such flag. An observer that could not
// have expressed a selection must not be told to re-run with one, so its
// rebuilds keep the generic wording no matter what the marker holds.
func EnsureForObserver(name string, cfg config.Config, projectDir string) error {
	return ensure(name, hydrateFromMarker(cfg), projectDir, false)
}

func EnsureExisting(name string, cfg config.Config) error {
	if sharedMode(name, cfg) {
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
			// The marker read MUST happen here, before buildImage overwrites it.
			prior, known := markerSelectionRefs(cfg)
			if !announceSelection {
				known = false
			}
			fmt.Fprintln(os.Stderr, rebuildNotice(prior, known, selectionRefs(cfg.Presets)))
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
	if !sharedMode(name, cfg) || len(cfg.Presets) == 0 {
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
