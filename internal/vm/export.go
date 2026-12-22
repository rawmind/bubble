package vm

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"bubble/internal/config"
	"bubble/internal/subprocess"
)

var hostHEADPattern = regexp.MustCompile("^[0-9a-f]{40}$|^[0-9a-f]{64}$")

const headMismatchMarker = "bubble-export: HOST_HEAD_MISMATCH"

const untrackedMarker = "bubble-export: UNTRACKED"
const exportLabelKey = "bubble.export"
const defaultOutputDirPerm = 0o700
const patchFilePerm = 0o600
const maxPatchBytes = 1 << 30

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

var runHostGitApply = func(projectDir string, patch []byte, args ...string) ([]byte, error) {
	full := append([]string{"-C", projectDir, "apply"}, args...)
	cmd := exec.Command("git", append(full, "-")...)
	cmd.Stdin = bytes.NewReader(patch)
	return cmd.CombinedOutput()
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

func buildExportContainerArgs(vmWorkspacePath, mountPoint, hostHEAD, runUser, projectName, imageTag string, noUntracked, dryRun bool) []string {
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
		"  git diff --no-ext-diff --no-textconv --stat \"$HOST_HEAD\" >&2\n" +
		"else\n" +
		"  git diff --no-ext-diff --no-textconv --binary \"$HOST_HEAD\"\n" +
		"  git diff --no-ext-diff --no-textconv --shortstat \"$HOST_HEAD\" >&2\n" +
		"fi\n" +
		"git reset -q >&2\n" +
		"echo \"" + untrackedMarker + "\" >&2\n" +
		"git ls-files --others --exclude-standard >&2\n"

	return []string{
		"sudo", "nerdctl", "run", "--rm",
		"--runtime", sandboxRuntime,
		"--security-opt=" + sandboxSecurityOpt,
		"--user", runUser,
		"--label", exportLabelKey + "=" + projectName,
		"-e", "HOST_HEAD=" + hostHEAD,
		"-e", "NO_UNTRACKED=" + envFlag(noUntracked),
		"-e", "DRY_RUN=" + envFlag(dryRun),
		"-e", "GIT_CONFIG_COUNT=2",
		"-e", "GIT_CONFIG_KEY_0=core.fsmonitor",
		"-e", "GIT_CONFIG_VALUE_0=false",
		"-e", "GIT_CONFIG_KEY_1=core.hooksPath",
		"-e", "GIT_CONFIG_VALUE_1=/dev/null",
		"-e", "GIT_PAGER=cat",
		"-v", vmWorkspacePath + ":" + mountPoint,
		"-w", mountPoint,
		imageTag,
		"sh", "-c", script,
	}
}

type cappedBuffer struct {
	buf      bytes.Buffer
	limit    int
	exceeded bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.exceeded || c.buf.Len()+len(p) > c.limit {
		c.exceeded = true
		return len(p), nil
	}
	return c.buf.Write(p)
}

var runExportContainer = func(name string, args ...string) ([]byte, []byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	cmd := boundedCommand(ctx, "limactl", append([]string{"shell", name, "--"}, args...)...)
	patch := &cappedBuffer{limit: maxPatchBytes}
	var diag bytes.Buffer
	cmd.Stdout = patch
	cmd.Stderr = &diag
	err := cmd.Run()
	if patch.exceeded {
		return nil, diag.Bytes(), fmt.Errorf("bubble: error: exported patch exceeds %d bytes; refusing to buffer it", maxPatchBytes)
	}
	return patch.buf.Bytes(), diag.Bytes(), explainTimeout(ctx, defaultSubprocessTimeout, err)
}

func writePatchFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".changes.patch-*")
	if err != nil {
		return fmt.Errorf("bubble: error: failed to write patch to %s: %w", path, err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return fmt.Errorf("bubble: error: failed to write patch to %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("bubble: error: failed to write patch to %s: %w", path, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("bubble: error: failed to write patch to %s: %w", path, err)
	}
	return nil
}

func applyPatchToHost(projectDir string, patch []byte, merge bool) error {
	if merge {
		if out, err := runHostGitApply(projectDir, patch, "--3way"); err != nil {
			return subprocess.WrapExitError("Failed to apply patch to host working tree", out, err)
		}
		return nil
	}
	if out, err := runHostGitApply(projectDir, patch, "--check"); err != nil {
		return fmt.Errorf("bubble: error: cannot apply cleanly — host working tree left untouched: %s", strings.TrimSpace(string(out)))
	}
	if out, err := runHostGitApply(projectDir, patch); err != nil {
		return subprocess.WrapExitError("Failed to apply patch to host working tree", out, err)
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

var ensureExistingVM = EnsureExisting

func refuseSymlinkedDir(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("bubble: error: could not inspect export output directory %s: %w", path, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("bubble: error: export output directory %s is not a plain directory (symlink or file); refusing to write through it — remove it and retry", path)
	}
	return nil
}

func ensureExportOutputDir(cfg config.Config) error {
	dir := cfg.OutputDir()
	for _, p := range []string{filepath.Dir(dir), dir} {
		if err := refuseSymlinkedDir(p); err != nil {
			return err
		}
	}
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

	if opts.Output != "" && opts.Output != "-" && isDefaultPatchPath(cfg.PatchFilePath(), opts.Output) {
		opts.Output = ""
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

	var patch, out []byte
	err = withWorkspaceLock(cfg, func() error {
		if err := refuseUnfinishedWorkspace(vmName, cfg); err != nil {
			return err
		}
		var runErr error
		patch, out, runErr = runExportContainer(vmName, buildExportContainerArgs(vmWorkspacePath, exportMountPoint(cfg), hostHEAD, cfg.ContainerdUser, cfg.Name, imageTagFor(vmName, cfg), opts.NoUntracked, opts.DryRun)...)
		return runErr
	})
	if err != nil {
		if strings.HasPrefix(err.Error(), "bubble: error:") {
			return err
		}
		if strings.Contains(string(out), headMismatchMarker) {
			return fmt.Errorf(
				"bubble: error: sandbox HEAD has diverged from host HEAD (%s) — either the host has moved on since this sandbox was populated, or the sandbox's own history was rewritten in place by a rebase or an amend. Check out the matching commit on the host before retrying, or run `bubble reset` to re-import the host project onto the host's current HEAD (WARNING: reset discards everything in the sandbox workspace that is not in the host project, including commits and changes made only inside the sandbox — export what you can first if unsure): %s",
				hostHEAD, strings.TrimSpace(string(out)),
			)
		}
		return subprocess.WrapExitError("Failed to export changes", out, err)
	}

	statSegment, untrackedSegment := parseExportSummary(string(out))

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

	if opts.Output == "" || opts.Output == "-" || opts.Apply {
		if err := ensureExportOutputDir(cfg); err != nil {
			return err
		}
		if err := writePatchFile(cfg.PatchFilePath(), patch); err != nil {
			return err
		}
	}
	empty := len(patch) == 0

	if opts.Apply {
		if err := applyPatchToHost(projectDir, patch, opts.Merge); err != nil {
			return err
		}
		fmt.Fprintf(infoW, "bubble: info: changes applied to the host working tree (unstaged, not committed)\n")
		printExportSummary(infoW, summary)
		return nil
	}

	switch opts.Output {
	case "-":
		if _, writeErr := os.Stdout.Write(patch); writeErr != nil {
			return fmt.Errorf("bubble: error: failed to stream patch to stdout: %w", writeErr)
		}
		if empty {
			fmt.Fprintf(infoW, "bubble: info: no changes found to export — an empty patch was streamed to stdout\n")
		} else {
			fmt.Fprintf(infoW, "bubble: info: patch streamed to stdout\n")
		}
	case "":
		if empty {
			fmt.Fprintf(infoW, "bubble: info: no changes found to export — an empty patch was written to %s\n", cfg.PatchFilePath())
		} else {
			fmt.Fprintf(infoW, "bubble: info: changes exported to %s\n", cfg.PatchFilePath())
		}
	default:
		if err := writePatchToOutput(cfg.PatchFilePath(), opts.Output, patch); err != nil {
			return err
		}
		if empty {
			fmt.Fprintf(infoW, "bubble: info: no changes found to export — an empty patch was written to %s\n", opts.Output)
		} else {
			fmt.Fprintf(infoW, "bubble: info: changes exported to %s\n", opts.Output)
		}
	}
	printExportSummary(infoW, summary)

	return nil
}

func isDefaultPatchPath(defaultPath, destPath string) bool {
	if abs, err := filepath.Abs(destPath); err == nil && abs == filepath.Clean(defaultPath) {
		return true
	}
	if filepath.Base(destPath) != filepath.Base(defaultPath) {
		return false
	}
	return sameFile(filepath.Dir(destPath), filepath.Dir(defaultPath))
}

func sameFile(a, b string) bool {
	aInfo, err := os.Stat(a)
	if err != nil {
		return false
	}
	bInfo, err := os.Lstat(b)
	if err != nil {
		return false
	}
	return os.SameFile(aInfo, bInfo)
}

func writePatchToOutput(defaultPath, destPath string, data []byte) error {
	defaultDir := filepath.Dir(defaultPath)
	for _, d := range []string{filepath.Dir(defaultDir), defaultDir} {
		if err := refuseSymlinkedDir(d); err != nil {
			return err
		}
	}
	if err := os.WriteFile(destPath, data, patchFilePerm); err != nil {
		return fmt.Errorf("bubble: error: failed to write patch to %s: %w", destPath, err)
	}
	if sameFile(destPath, defaultPath) {
		return nil
	}
	if err := os.Remove(defaultPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("bubble: error: failed to remove the stale default patch file: %w", err)
	}
	return nil
}

func parseExportSummary(raw string) (statSegment, untrackedSegment string) {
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

func exportMountPoint(cfg config.Config) string {
	if config.ValidRepoName(cfg.MainRepo) == nil {
		return workspaceMountPoint(cfg, cfg.MainRepo)
	}
	return "/home/" + cfg.ContainerdUser + "/bubble"
}
