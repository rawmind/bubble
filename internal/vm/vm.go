package vm

import (
	"fmt"
	"os"
	"strings"

	"bubble/internal/config"
	"bubble/internal/subprocess"
)

// createStartTimeout bounds every start-path limactl call — a generous
// window covering first-run gVisor/apt-get provisioning plus the embedded
// readiness probe's own internal 300s wait — so a stalled network fetch or
// broken VM boot surfaces as a bounded, reported error rather than blocking
// the bubble process indefinitely (T-02-07).
const createStartTimeout = "8m"

// resumeStartTimeout bounds every resume-path (stateStopped) limactl start
// call. Resuming an already-provisioned VM only waits for a normal VM boot
// — it never re-runs first-run gVisor/apt-get provisioning or the
// readiness probe's provisioning-specific wait — so a much shorter bound
// than createStartTimeout's generous first-run window is correct and
// intentional (VM-02). A hung or corrupted resume still surfaces as a
// bounded, reported error rather than blocking bubble indefinitely
// (T-02-10).
const resumeStartTimeout = "2m"

// unexpectedStateError reports an unrecognized Lima VM status (D-11). It
// is returned immediately by Ensure, before any create/start/provision/
// build subprocess call is attempted for this invocation.
func unexpectedStateError(name, status string) error {
	return fmt.Errorf("bubble: error: unexpected VM state %q for sandbox %q — inspect manually with `limactl list %s --json`", status, name, name)
}

// recoveryHintError reports a partial/interrupted first-run setup (D-09).
// It never triggers an auto-destroy or auto-retry — the user must
// copy-paste the suggested raw removal command themselves (D-10, bubble
// destroy is v2 backlog).
func recoveryHintError(name string) error {
	return fmt.Errorf("bubble: error: sandbox %q exists but setup did not finish — run `limactl delete %s` to remove it, then re-run bubble shell", name, name)
}

// noAutoCreateError reports that no sandbox exists for this project on the
// no-auto-create path (EnsureExisting). Like unexpectedStateError and
// recoveryHintError, it diagnoses and reports — it never silently
// remediates by creating a VM on the caller's behalf (Claude's Discretion,
// 04-CONTEXT.md: `bubble export` must never spin up a fresh, empty VM).
func noAutoCreateError(name string) error {
	return fmt.Errorf("bubble: error: no sandbox found for this project %q — run `bubble shell` first", name)
}

// sentinelCheckScript is the guest-side check run by checkSentinel. It
// emits a distinctive "present"/"absent" marker on stdout with an
// always-zero exit code (WR-04) — rather than relying on `test -f`'s bare
// exit status, which is not guaranteed to be exclusively the forwarded
// guest command's exit code across all `limactl shell` failure modes
// (e.g. some SSH/session-establishment failures could plausibly also
// surface as exit code 1). Disambiguating via stdout content means a
// transient connectivity/session problem now surfaces as a genuine,
// wrapped subprocess error instead of being silently misclassified as
// "sentinel absent" and steering the user toward destroying a healthy VM.
const sentinelCheckScript = `if [ -f "` + guestSentinelPath + `" ]; then echo present; else echo absent; fi`

// checkSentinel reports whether the VM-side setup-complete sentinel is
// present (D-07's idempotency guard). See sentinelCheckScript's doc
// comment for why this is disambiguated via a stdout marker rather than
// the guest command's raw exit code.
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

// Ensure is the top-level VM lifecycle orchestrator (VM-01, VM-03, VM-04).
// It detects the named sandbox's current Lima state and, depending on
// that state, creates+provisions, starts, or no-ops before confirming
// first-run setup completed (D-07/D-09) and building the bubble-agent
// image if it has not already been built (D-08).
//
// Ensure never auto-destroys, auto-deletes, or auto-retries a VM in
// response to a create/provision/start failure (D-09) — every failure
// returns an error to the user.
//
// Ensure takes an advisory, non-blocking file lock on cfg.SandboxDir for
// the duration of the create/start/build sequence (WR-03), so a second
// concurrent `bubble shell` invocation against the same project (e.g. two
// terminal tabs) fails fast with a clear "already in progress" error
// instead of racing into limactl/nerdctl and surfacing a confusing
// low-level subprocess failure.
//
// projectDir is the caller-resolved absolute project directory (D-01),
// consumed only by the stateNonexistent branch's buildLimaConfig call —
// mounts are fixed at VM-creation time (D-04) so a resumed/running VM's
// mounts are never re-derived from a later projectDir value.
func Ensure(name string, cfg config.Config, projectDir string) error {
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

		// 0o777 (not 0o755), and Chmod'd explicitly after MkdirAll since
		// MkdirAll's mode is subject to the host process's umask (022 by
		// default, which would silently downgrade 0o777 back to 0o755):
		// this directory is exposed into the guest via Lima's writable
		// virtiofs output mount, which does not support chown from the
		// guest side (confirmed live: even `sudo chown` inside the guest
		// fails with "Operation not permitted" against a virtiofs-shared
		// host path) — so the export container's non-root --user
		// cfg.ContainerdUser process (Phase 04.1) can only get write
		// access to /export/changes.patch if "other" already has it at
		// creation time, since the sandbox user's UID isn't known yet
		// (D-02's discovery happens later, after the image is built).
		if err := os.MkdirAll(cfg.OutputDir(), 0o777); err != nil {
			return fmt.Errorf("bubble: error: could not create export output directory: %w", err)
		}
		if err := os.Chmod(cfg.OutputDir(), 0o777); err != nil {
			return fmt.Errorf("bubble: error: could not set export output directory permissions: %w", err)
		}

		yamlDoc, err := buildLimaConfig(cpus, memGiB, provisionScript, projectDir, cfg.OutputDir())
		if err != nil {
			return err
		}

		if out, err := runCreate(name, yamlDoc); err != nil {
			return subprocess.WrapExitError("Failed to create VM", out, err)
		}
		if out, err := runStart(name, createStartTimeout); err != nil {
			return subprocess.WrapExitError("Failed to start VM", out, err)
		}

	case stateStopped:
		if out, err := runStart(name, resumeStartTimeout); err != nil {
			return subprocess.WrapExitError("Failed to start VM", out, err)
		}

	case stateRunning:
		// no subprocess call — fall through to the sentinel check
	}

	return ensureRunningAndReady(name, cfg)
}

// EnsureExisting is the sibling of Ensure used by commands that must never
// auto-create a VM — currently `bubble export`, per 04-CONTEXT.md's
// Claude's Discretion note on the no-sandbox prerequisite: `bubble export`
// must produce a clear "run `bubble shell` first" error instead of
// silently spinning up a fresh, empty VM. EnsureExisting never calls
// runCreate, buildLimaConfig, or os.MkdirAll(cfg.OutputDir()) under any
// detected VM state — a nonexistent VM is a hard stop (noAutoCreateError),
// not a creation trigger.
//
// EnsureExisting takes the same advisory, non-blocking file lock on
// cfg.SandboxDir that Ensure does (WR-03), for the same reason: to
// serialize concurrent invocations against the same VM.
func EnsureExisting(name string, cfg config.Config) error {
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
		// no subprocess call — fall through to the sentinel check
	}

	return ensureRunningAndReady(name, cfg)
}

// ensureRunningAndReady is the shared readiness tail both Ensure and
// EnsureExisting call once their respective state-dependent
// create/start/no-op branch has completed: it confirms the VM-side
// setup-complete sentinel is present (D-07/D-09), builds the bubble-agent
// image if it has not already been built or is stale (D-08, Pitfall 3),
// and unconditionally ensures the VM-native credential paths exist and are
// chowned to the sandbox user (D-03/D-04).
func ensureRunningAndReady(name string, cfg config.Config) error {
	ready, err := checkSentinel(name)
	if err != nil {
		return err
	}
	if !ready {
		return recoveryHintError(name)
	}

	current, err := imageMarkerIsCurrent(cfg)
	if err != nil {
		return fmt.Errorf("bubble: error: could not check image-built marker: %w", err)
	}
	if !current {
		if err := buildImage(name, cfg); err != nil {
			return err
		}
	}

	if err := ensureCredentialPaths(name, cfg); err != nil {
		return err
	}

	return nil
}

// ensureCredentialPaths unconditionally creates (if missing) and chowns the
// three VM-native credential paths under /home/<ContainerdUser>/... to the
// sandbox user's cached numeric UID/GID (D-03/D-04). It runs on every
// successful Ensure/EnsureExisting invocation, not merely when a fresh
// image was just built — this is what self-heals a VM created before this
// phase shipped, whose frozen pre-phase setup.sh never created these paths
// at all: ensureCredentialPaths creates them on the very next invocation,
// with no dependency on setup.sh having ever run the new logic.
//
// The .claude.json identity file's initial `{}` content is only written if
// the file does not already exist (matching setup.sh's old idempotency
// shape so a restart never truncates a real OAuth identity file); the
// chown itself is never gated behind that existence check and runs every
// single invocation (D-04/Pitfall 5).
func ensureCredentialPaths(name string, cfg config.Config) error {
	uid, gid, err := readRunUserIDs(cfg)
	if err != nil {
		return err
	}

	home := "/home/" + cfg.ContainerdUser
	claudeDir := home + "/.claude"
	cursorDir := home + "/.cursor"
	claudeJSON := home + "/.claude.json"

	uidGid := uid + ":" + gid
	script := fmt.Sprintf(
		"set -e\nmkdir -p -m 0700 %q %q\nif [ ! -f %q ]; then printf '{}' > %q; chmod 0600 %q; fi\nchown -R %q %q %q %q\n",
		claudeDir, cursorDir,
		claudeJSON, claudeJSON, claudeJSON,
		uidGid, claudeDir, cursorDir, claudeJSON,
	)

	if out, err := runShellExec(name, "sudo", "sh", "-c", script); err != nil {
		return subprocess.WrapExitError("Failed to prepare sandbox credential paths", out, err)
	}

	return nil
}

func DestroyVM(name string) error {
	if out, err := runDestroy(name); err != nil {
		return subprocess.WrapExitError("Failed to destroy VM", out, err)
	}
	return nil
}
