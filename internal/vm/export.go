package vm

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"bubble/internal/config"
	"bubble/internal/readout"
	"bubble/internal/subprocess"
)

var hostHEADPattern = regexp.MustCompile("^[0-9a-f]{40}$|^[0-9a-f]{64}$")

const headMismatchMarker = "bubble-export: HOST_HEAD_MISMATCH"

const untrackedMarker = "bubble-export: UNTRACKED"

const hiddenMarker = "bubble-export: HIDDEN"

const hiddenConflictMarker = "bubble-export: HIDDEN_CONFLICT"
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
	Repo        string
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

var runHostGitApplyNumstat = func(patch []byte, reverse bool) ([]byte, error) {
	args := []string{"apply", "--numstat", "-z", "-"}
	if reverse {
		args = []string{"apply", "-R", "--numstat", "-z", "-"}
	}
	cmd := exec.Command("git", args...)
	cmd.Dir = os.TempDir()
	cmd.Stdin = bytes.NewReader(patch)
	return cmd.Output()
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
		"EXPORT_INDEX=$(mktemp \"$(git rev-parse --absolute-git-dir)/bubble-export-index.XXXXXX\")\n" +
		"trap 'rm -f \"$EXPORT_INDEX\"' EXIT\n" +
		"REAL_INDEX=$(git rev-parse --git-path index)\n" +
		"if [ -f \"$REAL_INDEX\" ]; then cp \"$REAL_INDEX\" \"$EXPORT_INDEX\"; else rm -f \"$EXPORT_INDEX\"; fi\n" +
		"GITDIR=$(git rev-parse --absolute-git-dir)\n" +
		"HIDDEN_LIST=$(mktemp \"$GITDIR/bubble-export-hidden.XXXXXX\")\n" +
		"HIDDEN_MISSING=$(mktemp \"$GITDIR/bubble-export-missing.XXXXXX\")\n" +
		"HIDDEN_ENTRIES=$(mktemp \"$GITDIR/bubble-export-entries.XXXXXX\")\n" +
		"HIDDEN_KEPT=$(mktemp \"$GITDIR/bubble-export-kept.XXXXXX\")\n" +
		"HIDDEN_CONFLICTS=$(mktemp \"$GITDIR/bubble-export-conflicts.XXXXXX\")\n" +
		"trap 'rm -f \"$EXPORT_INDEX\" \"$HIDDEN_LIST\" \"$HIDDEN_MISSING\" \"$HIDDEN_ENTRIES\" \"$HIDDEN_KEPT\" \"$HIDDEN_CONFLICTS\"' EXIT\n" +
		"cat >\"$HIDDEN_LIST\"\n" +
		"if [ -s \"$HIDDEN_LIST\" ]; then\n" +
		"  xargs -0 -r env CONFLICTS=\"$HIDDEN_CONFLICTS\" sh -c 'for p; do q=$p; while case $q in */*) true;; *) false;; esac; do q=${q%/*}; if [ -L \"$q\" ] || { [ -e \"$q\" ] && [ ! -d \"$q\" ]; }; then printf \"%s\\n\" \"$q\" >>\"$CONFLICTS\"; fi; done; [ -e \"$p\" ] || [ -L \"$p\" ] || printf \"%s\\0\" \"$p\"; done' sh <\"$HIDDEN_LIST\" >\"$HIDDEN_MISSING\"\n" +
		"  if [ -s \"$HIDDEN_CONFLICTS\" ]; then\n" +
		"    echo \"" + hiddenConflictMarker + " $(head -n 1 \"$HIDDEN_CONFLICTS\")\" >&2\n" +
		"    exit 18\n" +
		"  fi\n" +
		"  if [ -s \"$HIDDEN_MISSING\" ]; then\n" +
		"    GIT_INDEX_FILE=\"$EXPORT_INDEX\" git update-index -z --force-remove --stdin <\"$HIDDEN_MISSING\"\n" +
		"    xargs -0 -r env GIT_LITERAL_PATHSPECS=1 git ls-tree -z \"$HOST_HEAD\" -- <\"$HIDDEN_MISSING\" >\"$HIDDEN_ENTRIES\"\n" +
		"    GIT_INDEX_FILE=\"$EXPORT_INDEX\" git update-index -z --index-info <\"$HIDDEN_ENTRIES\"\n" +
		"    xargs -0 -r env GIT_LITERAL_PATHSPECS=1 git ls-tree -z --name-only \"$HOST_HEAD\" -- <\"$HIDDEN_MISSING\" >\"$HIDDEN_KEPT\"\n" +
		"    GIT_INDEX_FILE=\"$EXPORT_INDEX\" git update-index -z --skip-worktree --stdin <\"$HIDDEN_KEPT\"\n" +
		"  fi\n" +
		"fi\n" +
		"if [ -z \"$NO_UNTRACKED\" ]; then\n" +
		"  git ls-files -z --others --exclude-standard | GIT_INDEX_FILE=\"$EXPORT_INDEX\" xargs -0 -r git add -N\n" +
		"fi\n" +
		"if [ -n \"$DRY_RUN\" ]; then\n" +
		"  GIT_INDEX_FILE=\"$EXPORT_INDEX\" git diff --no-ext-diff --no-textconv --no-renames --no-color --src-prefix=a/ --dst-prefix=b/ --stat \"$HOST_HEAD\" >&2\n" +
		"else\n" +
		"  GIT_INDEX_FILE=\"$EXPORT_INDEX\" git diff --no-ext-diff --no-textconv --no-renames --no-color --src-prefix=a/ --dst-prefix=b/ --binary \"$HOST_HEAD\"\n" +
		"  GIT_INDEX_FILE=\"$EXPORT_INDEX\" git diff --no-ext-diff --no-textconv --no-renames --no-color --src-prefix=a/ --dst-prefix=b/ --shortstat \"$HOST_HEAD\" >&2\n" +
		"fi\n" +
		"echo \"" + untrackedMarker + "\" >&2\n" +
		"git ls-files --others --exclude-standard >&2\n" +
		"echo \"" + hiddenMarker + " $(tr -cd '\\000' <\"$HIDDEN_KEPT\" | wc -c)\" >&2\n"

	return []string{
		"sudo", "nerdctl", "run", "--rm", "-i",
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
		"-e", "GIT_NO_REPLACE_OBJECTS=1",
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

var runExportContainer = func(name string, stdin []byte, args ...string) ([]byte, []byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	cmd := boundedCommand(ctx, "limactl", append([]string{"shell", name, "--"}, args...)...)
	cmd.Stdin = bytes.NewReader(stdin)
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
	if err := refuseCopiesAndRenames(patch); err != nil {
		return fmt.Errorf("bubble: error: refusing to apply a patch that %v — host working tree left untouched", err)
	}
	if merge {
		if out, err := runHostGitApply(projectDir, patch, "--3way"); err != nil {
			return subprocess.WrapExitError("Failed to apply patch to host working tree", readout.Console(out), err)
		}
		return nil
	}
	if out, err := runHostGitApply(projectDir, patch, "--check"); err != nil {
		return fmt.Errorf("bubble: error: cannot apply cleanly — host working tree left untouched: %s", readout.Field(strings.TrimSpace(string(out))))
	}
	if out, err := runHostGitApply(projectDir, patch); err != nil {
		return subprocess.WrapExitError("Failed to apply patch to host working tree", readout.Console(out), err)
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

type exportTarget struct {
	name        string
	added       bool
	hostDir     string
	defaultPath string
	hostHEAD    string
	vmPath      string
	mountPoint  string
}

type exportResult struct {
	target  exportTarget
	patch   []byte
	summary string
}

func exportTargets(cfg config.Config, projectDir, only string) ([]exportTarget, bool, error) {
	multi := len(cfg.WritableRepos()) > 1
	main := exportTarget{name: cfg.MainRepo, hostDir: projectDir, defaultPath: cfg.PatchFilePath()}
	if multi {
		main.defaultPath = cfg.RepoPatchFilePath(cfg.MainRepo)
	}
	targets := []exportTarget{}
	if only == "" || only == cfg.MainRepo {
		targets = append(targets, main)
	}
	found := only == "" || only == cfg.MainRepo
	for _, repo := range cfg.AddedRepos {
		if only != "" && repo.Name != only {
			continue
		}
		found = true
		if !repo.Writable {
			if only != "" {
				return nil, multi, fmt.Errorf("bubble: error: repo %s is read-only, so it is never exported; the agent cannot change it", repo.Name)
			}
			continue
		}
		targets = append(targets, exportTarget{name: repo.Name, added: true, hostDir: repo.Path, defaultPath: cfg.RepoPatchFilePath(repo.Name)})
	}
	if !found {
		return nil, multi, fmt.Errorf("bubble: error: no repo named %q in this workspace — `bubble repo ls` lists them", only)
	}
	return targets, multi, nil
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

	targets, multi, err := exportTargets(cfg, projectDir, opts.Repo)
	if err != nil {
		return err
	}
	if len(targets) == 1 && opts.Output != "" && opts.Output != "-" && isDefaultPatchPath(targets[0].defaultPath, opts.Output) {
		opts.Output = ""
	}
	if len(targets) > 1 && opts.Output != "" {
		return fmt.Errorf("bubble: error: this workspace has %d writable repos (%s), so -o/--output and --stdout need --repo <name>; without them, bubble export writes one patch per repo to %s", len(targets), strings.Join(cfg.WritableRepos(), ", "), cfg.OutputDir())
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

	for i := range targets {
		head, err := hostGitHEAD(targets[i].hostDir)
		if err != nil {
			if multi {
				return fmt.Errorf("repo %s: %w", targets[i].name, err)
			}
			return err
		}
		targets[i].hostHEAD = head
	}

	guestHome, err := resolveGuestHome(vmName)
	if err != nil {
		return err
	}
	for i := range targets {
		if targets[i].added {
			targets[i].vmPath, _ = addedRepoPaths(guestHome, vmName, cfg, targets[i].name)
			targets[i].mountPoint = workspaceMountPoint(cfg, targets[i].name)
		} else {
			targets[i].vmPath = guestHome + "/" + workspaceRelPathFor(vmName, cfg)
			targets[i].mountPoint = exportMountPoint(cfg)
		}
	}

	var results []exportResult
	err = withWorkspaceLock(cfg, func() error {
		if err := refuseUnfinishedExportTargets(vmName, cfg, targets); err != nil {
			return err
		}
		for _, t := range targets {
			result, err := exportOne(vmName, cfg, t, opts, multi)
			if err != nil {
				return err
			}
			results = append(results, result)
		}
		return nil
	})
	if err != nil {
		return err
	}

	if opts.DryRun {
		if len(results) == 1 && !multi {
			if results[0].summary != "" {
				fmt.Fprintln(infoW, results[0].summary)
			}
			return nil
		}
		for _, r := range results {
			fmt.Fprintf(infoW, "bubble: info: repo %s:\n", r.target.name)
			if r.summary == "" {
				fmt.Fprintln(infoW, "  no changes")
				continue
			}
			fmt.Fprintln(infoW, r.summary)
		}
		return nil
	}

	if len(results) == 1 {
		if err := writeSingleExport(cfg, results[0], opts, infoW, multi); err != nil {
			return err
		}
		if opts.Repo == "" {
			written := []string{}
			if opts.Output == "" || opts.Output == "-" || opts.Apply {
				written = append(written, results[0].target.defaultPath)
			}
			if opts.Output != "" && opts.Output != "-" {
				written = append(written, opts.Output)
			}
			removeStalePatches(cfg, written)
		} else {
			noteOtherPatches(cfg, results[0].target.defaultPath, infoW)
		}
		return nil
	}
	return writeMultiExport(cfg, results, opts, infoW)
}

func refuseUnfinishedExportTargets(vmName string, cfg config.Config, targets []exportTarget) error {
	var added []config.Repo
	for _, t := range targets {
		if !t.added {
			if err := refuseUnfinishedWorkspace(vmName, cfg); err != nil {
				return err
			}
			continue
		}
		for _, repo := range cfg.AddedRepos {
			if repo.Name == t.name {
				added = append(added, repo)
			}
		}
	}
	if len(added) == 0 {
		return nil
	}
	only := cfg
	only.AddedRepos = added
	states, err := probeAddedRepos(vmName, only)
	if err != nil {
		return err
	}
	for _, repo := range added {
		if addedRepoNeedsCopy(repo, states[repo.Name]) {
			return fmt.Errorf("bubble: error: repo %s is not fully copied into the sandbox, so there is nothing reliable to export from it — run `bubble shell` to finish copying it, or `bubble export --repo <name>` for another repo, then re-run", repo.Name)
		}
	}
	return nil
}

func exportOne(vmName string, cfg config.Config, t exportTarget, opts ExportOptions, multi bool) (exportResult, error) {
	addedName := ""
	if t.added {
		addedName = t.name
	}
	record, err := recordedCopy(cfg, addedName, t.hostDir)
	if err != nil {
		return exportResult{}, err
	}
	patch, out, err := runExportContainer(vmName, record.hidden, buildExportContainerArgs(t.vmPath, t.mountPoint, t.hostHEAD, cfg.ContainerdUser, cfg.Name, imageTagFor(vmName, cfg), opts.NoUntracked, opts.DryRun)...)
	out = readout.Console(out)
	if err != nil {
		if strings.HasPrefix(err.Error(), "bubble: error:") {
			return exportResult{}, err
		}
		if conflict := hiddenConflict(string(out)); conflict != "" {
			where := ""
			if multi {
				where = " of repo " + t.name
			}
			return exportResult{}, fmt.Errorf("bubble: error: the sandbox copy%s has a file or symlink at %s, where .bubbleignore kept a folder out of the sandbox, so bubble cannot tell its files apart from the agent's work — nothing was written. Move or remove %s in the sandbox, then export again", where, readout.Inline(conflict), readout.Inline(conflict))
		}
		if strings.Contains(string(out), headMismatchMarker) {
			if !multi {
				return exportResult{}, fmt.Errorf(
					"bubble: error: sandbox HEAD has diverged from host HEAD (%s) — either the host has moved on since this sandbox was populated, or the sandbox's own history was rewritten in place by a rebase or an amend. Check out the matching commit on the host before retrying, or run `bubble reset` to re-import the host project onto the host's current HEAD (WARNING: reset discards everything in the sandbox workspace that is not in the host project, including commits and changes made only inside the sandbox — export what you can first if unsure): %s",
					t.hostHEAD, strings.TrimSpace(string(out)),
				)
			}
			reset := "run `bubble reset --repo " + t.name + "` to copy it in again (WARNING: that discards its changes made only inside the sandbox)"
			if !t.added {
				reset = "run `bubble reset` to copy it in again (WARNING: that copies every repo in again and discards the unexported changes in all of them, so export the other repos first)"
			}
			return exportResult{}, fmt.Errorf(
				"bubble: error: repo %s: its sandbox HEAD has diverged from its host HEAD (%s) in %s — either that host repo has moved on since it was copied in, or the sandbox's own history was rewritten by a rebase or an amend. Nothing was written. Check out the matching commit in that host repo and retry, export the other repos with `bubble export --repo <name>`, or %s: %s",
				t.name, t.hostHEAD, readout.Inline(t.hostDir), reset, strings.TrimSpace(string(out)),
			)
		}
		context := "Failed to export changes"
		if multi {
			context = "Failed to export changes of repo " + t.name
		}
		return exportResult{}, subprocess.WrapExitError(context, out, err)
	}

	statSegment, untrackedSegment := parseExportSummary(string(out))
	var untracked []string
	for _, line := range strings.Split(strings.TrimSpace(untrackedSegment), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			untracked = append(untracked, line)
		}
	}
	of := ""
	if multi {
		of = " of repo " + t.name
	}
	if err := refuseCopiesAndRenames(patch); err != nil {
		return exportResult{}, fmt.Errorf("bubble: error: the patch%s from the sandbox %v, which an export never does — git apply would read that file from the host, so nothing was written", of, err)
	}
	touched, err := refuseChangesOutsideTheCopy(patch, record.copied, t.hostDir, of)
	if err != nil {
		return exportResult{}, err
	}
	if len(touched) > 0 {
		had := map[string]bool{}
		for _, name := range strings.Split(string(record.copied), "\x00") {
			had[name] = true
		}
		for _, path := range touched {
			if !had[path] {
				had[path] = true
				record.copied = append(append(record.copied, path...), 0)
			}
		}
		if err := writeCopyRecord(cfg, addedName, record); err != nil {
			return exportResult{}, err
		}
	}
	if kept := parseHiddenKept(string(out)); kept > 0 {
		of := ""
		if multi {
			of = " of repo " + t.name
		}
		fmt.Fprintf(os.Stderr, "bubble: info: %d tracked file(s)%s that .bubbleignore keeps out of the sandbox are not in the patch, so they stay as they are on the host\n", kept, of)
	}
	if opts.NoUntracked && len(untracked) > 0 {
		where := ""
		if multi {
			where = " of repo " + t.name
		}
		fmt.Fprintf(os.Stderr, "bubble: warning: %d untracked file(s)%s were not included in the exported patch (never staged with git add): %s\n",
			len(untracked), where, strings.Join(untracked, ", "))
	}
	summary := strings.TrimSpace(statSegment)
	if !opts.DryRun && summary != "" {
		summary = readout.Inline(lastLine(summary))
	}
	return exportResult{target: t, patch: patch, summary: summary}, nil
}

func patchPaths(numstat []byte) []string {
	var paths []string
	for _, field := range strings.Split(string(numstat), "\x00") {
		if parts := strings.SplitN(field, "\t", 3); len(parts) == 3 {
			paths = append(paths, parts[2])
		}
	}
	return paths
}

type fileID struct{ dev, ino uint64 }

func fileIdentity(path string) (fileID, bool) {
	info, err := os.Lstat(path)
	if err != nil {
		return fileID{}, false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fileID{}, false
	}
	return fileID{uint64(st.Dev), uint64(st.Ino)}, true
}

func refuseChangesOutsideTheCopy(patch, copied []byte, hostDir, of string) ([]string, error) {
	if len(patch) == 0 {
		return nil, nil
	}
	forward, err := runHostGitApplyNumstat(patch, false)
	if err == nil {
		var reverse []byte
		reverse, err = runHostGitApplyNumstat(patch, true)
		backward := patchPaths(reverse)
		slices.Reverse(backward)
		if err == nil && !slices.Equal(patchPaths(forward), backward) {
			return nil, fmt.Errorf("bubble: error: the patch%s from the sandbox names a file under one name and writes it under another, which an export never does — git apply would move a host file, so nothing was written", of)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("bubble: error: could not read the patch%s to check which host files it changes, so nothing was written: %v", of, err)
	}
	had := map[string]bool{}
	for _, name := range strings.Split(string(copied), "\x00") {
		if name != "" {
			had[name] = true
		}
	}
	var hadIDs map[fileID]bool
	touched := patchPaths(forward)
	for _, path := range touched {
		if had[path] {
			continue
		}
		info, err := os.Lstat(filepath.Join(hostDir, path))
		if os.IsNotExist(err) {
			continue
		}
		if err == nil && !info.IsDir() {
			if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Nlink == 1 {
				if hadIDs == nil {
					hadIDs = map[fileID]bool{}
					for name := range had {
						if id, ok := fileIdentity(filepath.Join(hostDir, name)); ok {
							hadIDs[id] = true
						}
					}
				}
				if id, ok := fileIdentity(filepath.Join(hostDir, path)); ok && hadIDs[id] {
					continue
				}
			}
		}
		return nil, fmt.Errorf("bubble: error: the patch%s from the sandbox changes %s, which the sandbox copy never had (.bubbleignore kept it out, or it appeared on the host after the copy), so the agent never saw the host's version — nothing was written. Remove that path in the sandbox, or take it out of .bubbleignore and copy the repo in again, then export again", of, readout.Inline(path))
	}
	return touched, nil
}

var patchCopySources = [][]byte{[]byte("copy from "), []byte("rename from ")}

func refuseCopiesAndRenames(patch []byte) error {
	for _, line := range bytes.Split(patch, []byte("\n")) {
		for _, prefix := range patchCopySources {
			if bytes.HasPrefix(line, prefix) {
				return fmt.Errorf("names a file to copy or rename (%s)", readout.Inline(string(line)))
			}
		}
	}
	return nil
}

func writeSingleExport(cfg config.Config, r exportResult, opts ExportOptions, infoW io.Writer, multi bool) error {
	defaultPath := r.target.defaultPath
	patch := r.patch
	if opts.Output == "" || opts.Output == "-" || opts.Apply {
		if err := ensureExportOutputDir(cfg); err != nil {
			return err
		}
		if err := writePatchFile(defaultPath, patch); err != nil {
			return err
		}
	}
	empty := len(patch) == 0
	of := ""
	if multi {
		of = " of repo " + r.target.name
	}

	if opts.Apply {
		if empty {
			fmt.Fprintf(infoW, "bubble: info: no changes%s found to export — nothing was applied\n", of)
			return nil
		}
		if err := applyPatchToHost(r.target.hostDir, patch, opts.Merge); err != nil {
			return err
		}
		fmt.Fprintf(infoW, "bubble: info: changes%s applied to the host working tree (unstaged, not committed)\n", of)
		printExportSummary(infoW, r.summary)
		return nil
	}

	switch opts.Output {
	case "-":
		if _, writeErr := os.Stdout.Write(patch); writeErr != nil {
			return fmt.Errorf("bubble: error: failed to stream patch to stdout: %w", writeErr)
		}
		if empty {
			fmt.Fprintf(infoW, "bubble: info: no changes%s found to export — an empty patch was streamed to stdout\n", of)
		} else {
			fmt.Fprintf(infoW, "bubble: info: patch%s streamed to stdout\n", of)
		}
	case "":
		if empty {
			fmt.Fprintf(infoW, "bubble: info: no changes%s found to export — an empty patch was written to %s\n", of, defaultPath)
		} else {
			fmt.Fprintf(infoW, "bubble: info: changes%s exported to %s\n", of, defaultPath)
		}
	default:
		if err := writePatchToOutput(defaultPath, opts.Output, patch); err != nil {
			return err
		}
		if empty {
			fmt.Fprintf(infoW, "bubble: info: no changes%s found to export — an empty patch was written to %s\n", of, opts.Output)
		} else {
			fmt.Fprintf(infoW, "bubble: info: changes%s exported to %s\n", of, opts.Output)
		}
	}
	printExportSummary(infoW, r.summary)
	return nil
}

func writeMultiExport(cfg config.Config, results []exportResult, opts ExportOptions, infoW io.Writer) error {
	if err := ensureExportOutputDir(cfg); err != nil {
		return err
	}
	var written []string
	for _, r := range results {
		if err := writePatchFile(r.target.defaultPath, r.patch); err != nil {
			return err
		}
		written = append(written, r.target.defaultPath)
	}
	removeStalePatches(cfg, written)

	if opts.Apply {
		if err := applyPatchesToHost(results, opts.Merge); err != nil {
			return err
		}
		if !anyPatch(results) {
			fmt.Fprintf(infoW, "bubble: info: no changes found to export — nothing was applied; the empty patches are in %s\n", cfg.OutputDir())
			printMultiSummary(infoW, cfg, results)
			return nil
		}
		fmt.Fprintf(infoW, "bubble: info: changes applied to the host working trees (unstaged, not committed); the patches are also in %s\n", cfg.OutputDir())
	} else {
		fmt.Fprintf(infoW, "bubble: info: one patch per writable repo exported to %s\n", cfg.OutputDir())
	}
	printMultiSummary(infoW, cfg, results)
	return nil
}

func anyPatch(results []exportResult) bool {
	for _, r := range results {
		if len(r.patch) > 0 {
			return true
		}
	}
	return false
}

func printMultiSummary(w io.Writer, cfg config.Config, results []exportResult) {
	for _, r := range results {
		summary := r.summary
		if len(r.patch) == 0 {
			summary = "no changes"
		}
		fmt.Fprintf(w, "bubble: info:   %s: %s (%s)\n", r.target.name, summary, filepath.Base(r.target.defaultPath))
	}
	for _, repo := range cfg.AddedRepos {
		if !repo.Writable {
			fmt.Fprintf(w, "bubble: info:   %s: read-only, not exported\n", repo.Name)
		}
	}
}

func applyPatchesToHost(results []exportResult, merge bool) error {
	var pending []exportResult
	for _, r := range results {
		if err := refuseCopiesAndRenames(r.patch); err != nil {
			return fmt.Errorf("bubble: error: refusing to apply the patch of repo %s, which %v — no host repo was changed", r.target.name, err)
		}
		if len(r.patch) > 0 {
			pending = append(pending, r)
		}
	}
	if !merge {
		var refusals []string
		for _, r := range pending {
			if out, err := runHostGitApply(r.target.hostDir, r.patch, "--check"); err != nil {
				refusals = append(refusals, fmt.Sprintf("repo %s: %s", r.target.name, readout.Field(strings.TrimSpace(string(out)))))
			}
		}
		if len(refusals) > 0 {
			return fmt.Errorf("bubble: error: cannot apply cleanly — no host repo was changed:\n%s", strings.Join(refusals, "\n"))
		}
	}
	var applied []string
	for i, r := range pending {
		args := []string{}
		if merge {
			args = append(args, "--3way")
		}
		if out, err := runHostGitApply(r.target.hostDir, r.patch, args...); err != nil {
			var rest []string
			for _, left := range pending[i+1:] {
				rest = append(rest, left.target.name)
			}
			failed := "it was not changed"
			if merge {
				failed = "it may now hold conflict markers or partly applied changes"
			}
			return fmt.Errorf("bubble: error: applying the patch of repo %s to %s failed, and %s: %s\nbubble: changed on the host before it: %s; not applied: %s. Each patch is also in the export folder, to apply by hand",
				r.target.name, readout.Inline(r.target.hostDir), failed, readout.Field(strings.TrimSpace(string(out))), listOrNone(applied), listOrNone(rest))
		}
		applied = append(applied, r.target.name)
	}
	return nil
}

func listOrNone(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

func bubblePatchPaths(cfg config.Config) []string {
	paths := []string{cfg.PatchFilePath()}
	if cfg.MainRepo != "" {
		paths = append(paths, cfg.RepoPatchFilePath(cfg.MainRepo))
	}
	for _, repo := range cfg.AddedRepos {
		paths = append(paths, cfg.RepoPatchFilePath(repo.Name))
	}
	return paths
}

func noteOtherPatches(cfg config.Config, written string, w io.Writer) {
	var others []string
	for _, path := range bubblePatchPaths(cfg) {
		if path == written {
			continue
		}
		if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
			others = append(others, filepath.Base(path))
		}
	}
	if len(others) > 0 {
		fmt.Fprintf(w, "bubble: note: the export folder still holds patches from an earlier export: %s\n", strings.Join(others, ", "))
	}
}

func removeStalePatches(cfg config.Config, keep []string) {
	for _, path := range bubblePatchPaths(cfg) {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		kept := false
		for _, k := range keep {
			if path == filepath.Clean(k) || sameFile(k, path) {
				kept = true
				break
			}
		}
		if !kept {
			if err := os.Remove(path); err != nil {
				slog.Debug("could not remove a stale patch", "path", path, "err", err)
			}
		}
	}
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

func hiddenConflict(raw string) string {
	idx := strings.LastIndex(raw, hiddenConflictMarker+" ")
	if idx < 0 {
		return ""
	}
	line, _, _ := strings.Cut(raw[idx+len(hiddenConflictMarker)+1:], "\n")
	return line
}

func parseHiddenKept(raw string) int {
	idx := strings.LastIndex(raw, "\n"+hiddenMarker+" ")
	if idx < 0 {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(raw[idx+len(hiddenMarker)+2:]))
	if err != nil {
		return 0
	}
	return n
}

func parseExportSummary(raw string) (statSegment, untrackedSegment string) {
	if idx := strings.LastIndex(raw, "\n"+hiddenMarker+" "); idx >= 0 {
		raw = raw[:idx+1]
	}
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
