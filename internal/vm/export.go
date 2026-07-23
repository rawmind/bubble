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

var hostHEADPattern = regexp.MustCompile("^[0-9a-f]{40}$|^[0-9a-f]{64}$")

const headMismatchMarker = "bubble-export: HOST_HEAD_MISMATCH"

func validateHostHEAD(head string) error {
	if hostHEADPattern.MatchString(head) {
		return nil
	}
	return fmt.Errorf("bubble: error: host git HEAD value %q is unexpected and could not be used as a host HEAD", head)
}

var runHostGitRevParse = func(projectDir string) ([]byte, error) {
	return exec.Command("git", "-C", projectDir, "rev-parse", "HEAD").CombinedOutput()
}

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

var lookupHostGit = exec.LookPath

func checkHostGitAvailable() error {
	if _, err := lookupHostGit("git"); err != nil {
		return fmt.Errorf("bubble: error: git not found on PATH — install it (e.g. via Xcode Command Line Tools: `xcode-select --install`) before running bubble export")
	}
	return nil
}

func buildExportContainerArgs(vmWorkspacePath, vmOutputPath, hostHEAD, runUser, imageTag string) []string {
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
		imageTag,
		"sh", "-c", script,
	}
}

func resolveGuestHome(name string) (string, error) {
	out, err := runShellExec(name, "sh", "-c", "echo $HOME")
	if err != nil {
		return "", subprocess.WrapExitError("Failed to resolve sandbox home directory", out, err)
	}
	return strings.TrimSpace(string(out)), nil
}

var ensureExistingVM = EnsureExisting

func ExportChanges(vmName string, cfg config.Config, projectDir string) error {
	if err := checkHostGitAvailable(); err != nil {
		return err
	}

	if err := ensureExistingVM(vmName, cfg); err != nil {
		return err
	}

	if err := ensureShellImage(vmName, cfg); err != nil {
		return err
	}

	hostHEAD, err := hostGitHEAD(projectDir)
	if err != nil {
		return err
	}

	guestHome, err := resolveGuestHome(vmName)
	if err != nil {
		return err
	}
	vmWorkspacePath := guestHome + "/" + workspaceRelPathFor(vmName, cfg)

	out, err := runShellExec(vmName, buildExportContainerArgs(vmWorkspacePath, cfg.OutputDir(), hostHEAD, cfg.ContainerdUser, imageTagFor(vmName, cfg))...)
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
