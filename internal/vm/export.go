package vm

import (
	"fmt"
	"os/exec"
	"regexp"
	"strings"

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
func buildExportContainerArgs(vmWorkspacePath, vmOutputPath, hostHEAD string) []string {
	script := "set -e\n" +
		"CONTAINER_HEAD=$(git rev-parse HEAD)\n" +
		"if [ \"$CONTAINER_HEAD\" != \"$HOST_HEAD\" ]; then\n" +
		"  echo \"" + headMismatchMarker + ": container=$CONTAINER_HEAD host=$HOST_HEAD\" >&2\n" +
		"  exit 17\n" +
		"fi\n" +
		"git diff --binary HEAD > /export/changes.patch\n" +
		"git ls-files --others --exclude-standard\n"

	return []string{
		"sudo", "nerdctl", "run", "--rm",
		"--runtime", "runsc",
		"--security-opt=no-new-privileges",
		"--user", "root",
		"-e", "HOST_HEAD=" + hostHEAD,
		"-v", vmWorkspacePath + ":/bubble",
		"-v", vmOutputPath + ":/export",
		"-w", "/bubble",
		"bubble-agent",
		"sh", "-c", script,
	}
}
