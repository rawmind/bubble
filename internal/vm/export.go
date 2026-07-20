package vm

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"bubble/internal/config"
	"bubble/internal/subprocess"
)

// hostHEADPattern accepts git's own `rev-parse HEAD` hex output: the
// SHA-1 object format (40 hex chars) and the SHA-256 object format (64 hex
// chars), lowercase only — matching git's own output casing exactly. No
// fuzzy/partial match is ever attempted against this pattern (D-03).
var hostHEADPattern = regexp.MustCompile("^[0-9a-f]{40}$|^[0-9a-f]{64}$")

// headMismatchMarker is the distinctive marker line the export container
// script (see buildExportContainerArgs) writes to stderr when its own
// `git rev-parse HEAD` does not exactly match the $HOST_HEAD environment
// variable. ExportChanges greps runShellExec's captured output for this
// exact string to disambiguate a genuine D-03 HEAD mismatch from any other
// container-run failure — it is never treated as a generic WrapExitError.
const headMismatchMarker = "bubble-export: HOST_HEAD_MISMATCH"

// validateHostHEAD reports whether head is a plausible git commit SHA
// (D-03) — a plain-ASCII-hex string equality check against hostHEADPattern,
// never a fuzzy/partial match. It is called by hostGitHEAD before a
// resolved host HEAD value is ever handed to buildExportContainerArgs.
func validateHostHEAD(head string) error {
	if hostHEADPattern.MatchString(head) {
		return nil
	}
	return fmt.Errorf("bubble: error: host git HEAD value %q is unexpected and could not be used as a host HEAD", head)
}

// runHostGitRevParse is an overridable package-level var, matching this
// codebase's established exec.go convention (runShellExec/runCreate), so
// hostGitHEAD's tests never invoke a real git binary.
var runHostGitRevParse = func(projectDir string) ([]byte, error) {
	return exec.Command("git", "-C", projectDir, "rev-parse", "HEAD").CombinedOutput()
}

// hostGitHEAD resolves the host project's current git HEAD SHA via
// runHostGitRevParse, trims it, and validates it via validateHostHEAD
// before returning — a malformed or unexpected value is treated as "could
// not determine host HEAD" and never reaches the container at all (T-04-04).
func hostGitHEAD(projectDir string) (string, error) {
	out, err := runHostGitRevParse(projectDir)
	if err != nil {
		return "", subprocess.WrapExitError("Failed to resolve host git HEAD", out, err)
	}

	head := strings.TrimSpace(string(out))
	if err := validateHostHEAD(head); err != nil {
		return "", err
	}
	return head, nil
}

// lookupHostGit is an overridable package-level var wrapping exec.LookPath,
// following this file's own package-level-var testability convention.
var lookupHostGit = exec.LookPath

// checkHostGitAvailable confirms git is present on the host's PATH before
// ExportChanges attempts to resolve a host HEAD or run any container.
func checkHostGitAvailable() error {
	if _, err := lookupHostGit("git"); err != nil {
		return fmt.Errorf("bubble: error: git not found on PATH — install it (e.g. via Xcode Command Line Tools: `xcode-select --install`) before running bubble export")
	}
	return nil
}

// buildExportContainerArgs constructs the non-interactive nerdctl argv
// (minus the "shell", name, "--" prefix that runShellExec's caller already
// prepends — see exec.go's runShellExec) used to export the sandbox's
// tracked changes as a patch file. It is pure and side-effect-free: unlike
// buildContainerRunArgs, it never prints an info line itself — the
// orchestrator (ExportChanges) owns any info/warning output.
//
// This container run is deliberately non-interactive: no interactive-TTY
// flag and no pty.Start call anywhere in this file (D-00). It deliberately
// mounts none of buildContainerRunArgs's three credential paths
// (/root/.claude, /root/.cursor, /root/.claude.json) — `git diff` needs no
// Claude Code credentials, so the attack surface here stays minimal.
// hostHEAD is passed into the container exclusively via the "-e
// HOST_HEAD=<value>" argv element — it is never string-interpolated into
// the embedded script's text (Pattern 2, T-04-04); the script only ever
// references it through the $HOST_HEAD shell variable. The script always
// includes "--binary" on its git diff invocation (D-00a) — a bare `git
// diff HEAD` is forbidden because it produces a patch `git apply` cannot
// fully apply for any repo containing a binary-file change.
//
// The guard is an ancestry check (`git merge-base --is-ancestor
// "$HOST_HEAD" HEAD`), not an exact-SHA-equality check (D-03's actual
// concern is a *stale* sandbox — the host's HEAD has moved past whatever
// commit the sandbox was synced from — not a sandbox that has simply
// advanced past an unchanged host HEAD by committing locally, which is the
// tool's own advertised primary workflow: an agent runs inside `bubble
// shell` and commits as it works). The diff itself runs against
// "$HOST_HEAD" (not the container's own, possibly-advanced HEAD), so the
// patch always captures every change since the host's synced commit,
// whether the sandbox committed zero, one, or many times on top of it, or
// simply left the changes uncommitted.
//
// The script `rm -f`s any pre-existing /export/changes.patch immediately
// before writing a fresh one — deliberately placed AFTER the HEAD-mismatch
// guard, never before it, so a failed/diverged export still never
// touches a pre-existing patch file (matching
// TestExportChanges_HeadMismatchNeverWritesPatchFile's contract). This is
// necessary, not cosmetic: /export is a bind mount, through gVisor
// (runsc), of a Lima virtiofs-backed host directory; that directory is
// world-writable (0o777, vm.go's Ensure stateNonexistent branch) so
// CREATE/UNLINK always succeed for any user, but virtiofs/gVisor's uid
// handling on this share never reliably leaves an *existing* file owned
// or write-permitted by the non-root runUser once any prior run created
// it — so shell `>` (a truncate-open, which needs file-level write
// permission) fails with "Permission denied" on every export after the
// first for a given sandbox. Removing the file first turns every export
// into a fresh create under the directory's already-permissive mode,
// matching the always-succeeds first-run path (live-reproduced against a
// real VM+container — see .planning/debug/export-permission-denied.md).
func buildExportContainerArgs(vmWorkspacePath, vmOutputPath, hostHEAD, runUser string) []string {
	script := "set -e\n" +
		"if ! git merge-base --is-ancestor \"$HOST_HEAD\" HEAD; then\n" +
		"  CONTAINER_HEAD=$(git rev-parse HEAD)\n" +
		"  echo \"" + headMismatchMarker + ": container=$CONTAINER_HEAD host=$HOST_HEAD\" >&2\n" +
		"  exit 17\n" +
		"fi\n" +
		"rm -f /export/changes.patch\n" +
		"git diff --binary \"$HOST_HEAD\" > /export/changes.patch\n" +
		"git ls-files --others --exclude-standard\n"

	return []string{
		"sudo", "nerdctl", "run", "--rm",
		"--runtime", "runsc",
		"--security-opt=no-new-privileges",
		"--user", runUser,
		"-e", "HOST_HEAD=" + hostHEAD,
		"-v", vmWorkspacePath + ":/home/" + runUser + "/bubble",
		"-v", vmOutputPath + ":/export",
		"-w", "/home/" + runUser + "/bubble",
		"bubble-agent",
		"sh", "-c", script,
	}
}

// resolveGuestHome resolves the sandbox's own guest-side $HOME via a fixed,
// non-interpolated probe script, mirroring runContainerShell/syncWorkspace's
// existing inline probe (shell.go) as a small, reusable helper for this
// file's own call site — shell.go's two existing literal copies are left
// untouched.
func resolveGuestHome(name string) (string, error) {
	out, err := runShellExec(name, "sh", "-c", "echo $HOME")
	if err != nil {
		return "", subprocess.WrapExitError("Failed to resolve sandbox home directory", out, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// ensureExistingVM is an overridable package-level var wrapping the Plan
// 04-01 EnsureExisting function, matching this file's own
// checkHostGitAvailable/lookupHostGit var-based pattern and this
// codebase's universal "always call through a package-level var"
// testability convention.
var ensureExistingVM = EnsureExisting

// ExportChanges is the top-level, non-interactive orchestrator for
// `bubble export` (D-00/D-01/D-03). It deliberately never calls
// syncWorkspace — D-00 forbids it, since syncWorkspace's --delete rsync
// would clobber the in-VM changes this function exists to export. It also
// deliberately performs no git-repository-root detection for projectDir:
// if the container's own git commands fail because projectDir (or its
// rsynced VM copy) is not a git repository root, that failure surfaces
// verbatim through this function's WrapExitError path below, which is
// accepted as sufficiently actionable (04-RESEARCH.md Pitfall 5, Open
// Question 2 — not a new detection mechanism, matches the "Low-Medium
// complexity" scope).
func ExportChanges(name string, cfg config.Config, projectDir string) error {
	if err := checkHostGitAvailable(); err != nil {
		return err
	}

	if err := ensureExistingVM(name, cfg); err != nil {
		return err
	}

	if err := ensureShellImage(name); err != nil {
		return err
	}

	hostHEAD, err := hostGitHEAD(projectDir)
	if err != nil {
		return err
	}

	guestHome, err := resolveGuestHome(name)
	if err != nil {
		return err
	}
	vmWorkspacePath := guestHome + "/" + config.VMWorkspaceDir

	out, err := runShellExec(name, buildExportContainerArgs(vmWorkspacePath, cfg.OutputDir(), hostHEAD, cfg.ContainerdUser)...)
	if err != nil {
		if strings.Contains(string(out), headMismatchMarker) {
			return fmt.Errorf(
				"bubble: error: sandbox HEAD has diverged from host HEAD (%s) — the host has moved on since this sandbox was last synced. Check out the matching commit on the host before retrying, or re-run `bubble shell` to resync the workspace onto the host's current HEAD (WARNING: resyncing discards any commits/changes made only inside the sandbox — export what you can first if unsure): %s",
				hostHEAD, strings.TrimSpace(string(out)),
			)
		}
		return subprocess.WrapExitError("Failed to export changes", out, err)
	}

	var untracked []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			untracked = append(untracked, line)
		}
	}
	if len(untracked) > 0 {
		fmt.Fprintf(os.Stderr, "bubble: warning: %d untracked file(s) were not included in the exported patch (never staged with git add): %s\n",
			len(untracked), strings.Join(untracked, ", "))
	}

	info, statErr := os.Stat(cfg.PatchFilePath())
	if statErr != nil {
		return fmt.Errorf("bubble: error: exported patch file could not be verified: %w", statErr)
	}

	if info.Size() == 0 {
		fmt.Fprintf(os.Stdout, "bubble: info: no changes found to export — an empty patch was written to %s\n", cfg.PatchFilePath())
	} else {
		fmt.Fprintf(os.Stdout, "bubble: info: changes exported to %s\n", cfg.PatchFilePath())
	}

	return nil
}
