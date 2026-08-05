package vm

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"bubble/internal/config"
	"bubble/internal/subprocess"
)

var hostHEADPattern = regexp.MustCompile("^[0-9a-f]{40}$|^[0-9a-f]{64}$")

const headMismatchMarker = "bubble-export: HOST_HEAD_MISMATCH"

const untrackedMarker = "bubble-export: UNTRACKED"
const defaultOutputDirPerm = 0o744

type ExportOptions struct {
	Apply       bool
	DryRun      bool
	Merge       bool
	NoUntracked bool
	Output      string
	InfoWriter  io.Writer
}

func validateHostHEAD(head string) error {
	if hostHEADPattern.MatchString(head) {
		return nil
	}
	return fmt.Errorf("bubble: error: host git HEAD value %q is unexpected and could not be used as a host HEAD", head)
}

var runHostGitRevParse = func(projectDir string) ([]byte, error) {
	return exec.Command("git", "-C", projectDir, "rev-parse", "HEAD").CombinedOutput()
}

var runHostGitApply = func(projectDir string, args ...string) ([]byte, error) {
	full := append([]string{"-C", projectDir, "apply"}, args...)
	return exec.Command("git", full...).CombinedOutput()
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

func envFlag(enabled bool) string {
	if enabled {
		return "1"
	}
	return ""
}

func buildExportContainerArgs(vmWorkspacePath, vmOutputPath, hostHEAD, runUser, imageTag string, noUntracked, dryRun bool) []string {
	script := "set -e\n" +
		"if ! git merge-base --is-ancestor \"$HOST_HEAD\" HEAD; then\n" +
		"  CONTAINER_HEAD=$(git rev-parse HEAD)\n" +
		"  echo \"" + headMismatchMarker + ": container=$CONTAINER_HEAD host=$HOST_HEAD\" >&2\n" +
		"  exit 17\n" +
		"fi\n" +
		"if [ -z \"$NO_UNTRACKED\" ]; then\n" +
		"  git ls-files -z --others --exclude-standard | xargs -0 -r git add -N\n" +
		"fi\n" +
		"if [ -n \"$DRY_RUN\" ]; then\n" +
		"  git diff --stat \"$HOST_HEAD\"\n" +
		"  git reset -q\n" +
		"  echo \"" + untrackedMarker + "\"\n" +
		"  git ls-files --others --exclude-standard\n" +
		"else\n" +
		"  rm -f /export/changes.patch\n" +
		"  git diff --binary \"$HOST_HEAD\" > /export/changes.patch\n" +
		"  git diff --shortstat \"$HOST_HEAD\"\n" +
		"  git reset -q\n" +
		"  echo \"" + untrackedMarker + "\"\n" +
		"  git ls-files --others --exclude-standard\n" +
		"fi\n"

	return []string{
		"sudo", "nerdctl", "run", "--rm",
		"--runtime", "runsc",
		"--security-opt=no-new-privileges",
		"--user", runUser,
		"-e", "HOST_HEAD=" + hostHEAD,
		"-e", "NO_UNTRACKED=" + envFlag(noUntracked),
		"-e", "DRY_RUN=" + envFlag(dryRun),
		"-v", vmWorkspacePath + ":/home/" + runUser + "/bubble",
		"-v", vmOutputPath + ":/export",
		"-w", "/home/" + runUser + "/bubble",
		imageTag,
		"sh", "-c", script,
	}
}

func applyPatchToHost(projectDir, patchPath string, merge bool) error {
	if merge {
		if out, err := runHostGitApply(projectDir, "--3way", patchPath); err != nil {
			return subprocess.WrapExitError("Failed to apply patch to host working tree", out, err)
		}
		return nil
	}
	if out, err := runHostGitApply(projectDir, "--check", patchPath); err != nil {
		return fmt.Errorf("bubble: error: cannot apply cleanly — host working tree left untouched: %s", strings.TrimSpace(string(out)))
	}
	if out, err := runHostGitApply(projectDir, patchPath); err != nil {
		return subprocess.WrapExitError("Failed to apply patch to host working tree", out, err)
	}
	return nil
}

func resolveGuestHome(name string) (string, error) {
	out, err := runShellExec(name, "sh", "-c", "echo $HOME")
	if err != nil {
		return "", subprocess.WrapExitError("Failed to resolve sandbox home directory", out, err)
	}
	return strings.TrimSpace(string(out)), nil
}

var ensureExistingVM = EnsureExisting

func ensureExportOutputDir(cfg config.Config) error {
	dir := cfg.OutputDir()
	if err := os.MkdirAll(dir, defaultOutputDirPerm); err != nil {
		return fmt.Errorf("bubble: error: could not create export output directory: %w", err)
	}
	if err := os.Chmod(dir, defaultOutputDirPerm); err != nil {
		return fmt.Errorf("bubble: error: could not set export output directory permissions: %w", err)
	}
	return nil
}

func ExportChanges(vmName string, cfg config.Config, projectDir string, opts ExportOptions) error {
	if opts.Merge && !opts.Apply {
		return fmt.Errorf("bubble: error: --merge is only valid together with --apply")
	}

	if err := ensureExportOutputDir(cfg); err != nil {
		return err
	}

	infoW := opts.InfoWriter
	if infoW == nil {
		infoW = os.Stdout
	}
	if opts.Output == "-" {
		infoW = os.Stderr
	}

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

	out, err := runShellExec(vmName, buildExportContainerArgs(vmWorkspacePath, cfg.OutputDir(), hostHEAD, cfg.ContainerdUser, imageTagFor(vmName, cfg), opts.NoUntracked, opts.DryRun)...)
	if err != nil {
		if strings.Contains(string(out), headMismatchMarker) {
			return fmt.Errorf(
				"bubble: error: sandbox HEAD has diverged from host HEAD (%s) — the host has moved on since this sandbox was last synced. Check out the matching commit on the host before retrying, or re-run `bubble shell` to resync the workspace onto the host's current HEAD (WARNING: resyncing discards any commits/changes made only inside the sandbox — export what you can first if unsure): %s",
				hostHEAD, strings.TrimSpace(string(out)),
			)
		}
		return subprocess.WrapExitError("Failed to export changes", out, err)
	}

	statSegment, untrackedSegment := parseExportStdout(string(out))

	var untracked []string
	for _, line := range strings.Split(strings.TrimSpace(untrackedSegment), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			untracked = append(untracked, line)
		}
	}
	if opts.NoUntracked && len(untracked) > 0 {
		fmt.Fprintf(os.Stderr, "bubble: warning: %d untracked file(s) were not included in the exported patch (never staged with git add): %s\n",
			len(untracked), strings.Join(untracked, ", "))
	}

	summary := strings.TrimSpace(statSegment)

	if opts.DryRun {
		if summary != "" {
			fmt.Fprintln(infoW, summary)
		}
		return nil
	}

	fileInfo, statErr := os.Stat(cfg.PatchFilePath())
	if statErr != nil {
		return fmt.Errorf("bubble: error: exported patch file could not be verified: %w", statErr)
	}

	if opts.Apply {
		if err := applyPatchToHost(projectDir, cfg.PatchFilePath(), opts.Merge); err != nil {
			return err
		}
		fmt.Fprintf(infoW, "bubble: info: changes applied to the host working tree (unstaged, not committed)\n")
		printExportSummary(infoW, summary)
		return nil
	}

	switch opts.Output {
	case "-":
		patchBytes, readErr := os.ReadFile(cfg.PatchFilePath())
		if readErr != nil {
			return fmt.Errorf("bubble: error: exported patch file could not be read: %w", readErr)
		}
		if _, writeErr := os.Stdout.Write(patchBytes); writeErr != nil {
			return fmt.Errorf("bubble: error: failed to stream patch to stdout: %w", writeErr)
		}
		if fileInfo.Size() == 0 {
			fmt.Fprintf(infoW, "bubble: info: no changes found to export — an empty patch was streamed to stdout\n")
		} else {
			fmt.Fprintf(infoW, "bubble: info: patch streamed to stdout\n")
		}
	case "":
		if fileInfo.Size() == 0 {
			fmt.Fprintf(infoW, "bubble: info: no changes found to export — an empty patch was written to %s\n", cfg.PatchFilePath())
		} else {
			fmt.Fprintf(infoW, "bubble: info: changes exported to %s\n", cfg.PatchFilePath())
		}
	default:
		if err := relocatePatch(cfg.PatchFilePath(), opts.Output); err != nil {
			return err
		}
		if fileInfo.Size() == 0 {
			fmt.Fprintf(infoW, "bubble: info: no changes found to export — an empty patch was written to %s\n", opts.Output)
		} else {
			fmt.Fprintf(infoW, "bubble: info: changes exported to %s\n", opts.Output)
		}
	}
	printExportSummary(infoW, summary)

	return nil
}

func relocatePatch(srcPath, destPath string) error {
	data, err := os.ReadFile(srcPath)
	if err != nil {
		return fmt.Errorf("bubble: error: exported patch file could not be read: %w", err)
	}
	if err := os.WriteFile(destPath, data, 0o644); err != nil {
		return fmt.Errorf("bubble: error: failed to write patch to %s: %w", destPath, err)
	}
	if err := os.Remove(srcPath); err != nil {
		return fmt.Errorf("bubble: error: failed to remove the default patch file after relocation: %w", err)
	}
	return nil
}

func parseExportStdout(raw string) (statSegment, untrackedSegment string) {
	if idx := strings.Index(raw, untrackedMarker); idx >= 0 {
		return raw[:idx], raw[idx+len(untrackedMarker):]
	}
	return "", raw
}

func printExportSummary(w io.Writer, shortstat string) {
	if shortstat == "" {
		return
	}
	fmt.Fprintf(w, "bubble: info: %s\n", shortstat)
}
