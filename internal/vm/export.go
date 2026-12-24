package vm

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"bubble/internal/config"
	"bubble/internal/copyrecord"
	"bubble/internal/readout"
	"bubble/internal/subprocess"
)

var hostHEADPattern = regexp.MustCompile("^[0-9a-f]{40}$|^[0-9a-f]{64}$")

const exportLabelKey = "bubble.export"
const defaultOutputDirPerm = 0o700
const patchFilePerm = 0o600
const maxPatchBytes = 1 << 30
const maxNamedPaths = 20

const (
	PendingApplied = "applied"
	PendingDropped = "dropped"
)

type ExportOptions struct {
	Apply       bool
	DryRun      bool
	Merge       bool
	NoUntracked bool
	AllowDelete bool
	Pending     string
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
	cmd := exec.Command("git", "-C", projectDir, "rev-parse", "HEAD")
	cmd.Env = copyrecord.HostGitEnv()
	return cmd.CombinedOutput()
}

var runHostGitApply = func(projectDir string, patch []byte, args ...string) ([]byte, error) {
	full := append([]string{"-C", projectDir, "apply"}, args...)
	cmd := exec.Command("git", append(full, "-")...)
	cmd.Env = copyrecord.HostGitEnv()
	cmd.Stdin = bytes.NewReader(patch)
	return cmd.CombinedOutput()
}

func hostApplyArgs(hostDir string, args ...string) ([]string, error) {
	full := append([]string{"--whitespace=nowarn"}, args...)
	out, err := copyrecord.HostGit(hostDir, nil, "rev-parse", "--show-prefix")
	if err != nil {
		if copyrecord.IsNotAGitRepo(err) {
			return full, nil
		}
		return nil, fmt.Errorf("bubble: error: could not find where %s sits in its git repo: %w", readout.Inline(hostDir), err)
	}
	if prefix := strings.TrimSuffix(strings.TrimSuffix(string(out), "\n"), "/"); prefix != "" {
		full = append(full, "--directory="+prefix)
	}
	return full, nil
}

func applyOnHost(hostDir string, patch []byte, args ...string) ([]byte, error) {
	full, err := hostApplyArgs(hostDir, args...)
	if err != nil {
		return nil, err
	}
	return runHostGitApply(hostDir, patch, full...)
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
	if err := tmp.Sync(); err != nil {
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
	vmPath      string
	recordDir   string
}

func exportTargets(cfg config.Config, projectDir, only string) ([]exportTarget, bool, error) {
	multi := len(cfg.WritableRepos()) > 1
	main := exportTarget{name: cfg.MainRepo, hostDir: projectDir, defaultPath: cfg.PatchFilePath(), recordDir: copyRecordDir(cfg, copyRecordKey(""))}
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
		targets = append(targets, exportTarget{name: repo.Name, added: true, hostDir: repo.Path, defaultPath: cfg.RepoPatchFilePath(repo.Name), recordDir: copyRecordDir(cfg, copyRecordKey(repo.Name))})
	}
	if !found {
		return nil, multi, fmt.Errorf("bubble: error: no repo named %q in this workspace — `bubble repo ls` lists them", only)
	}
	return targets, multi, nil
}

func resolveTargetPaths(vmName string, cfg config.Config, targets []exportTarget) error {
	guestHome, err := resolveGuestHome(vmName)
	if err != nil {
		return err
	}
	for i := range targets {
		if targets[i].added {
			targets[i].vmPath, _ = addedRepoPaths(guestHome, vmName, cfg, targets[i].name)
		} else {
			targets[i].vmPath = guestHome + "/" + workspaceRelPathFor(vmName, cfg)
		}
	}
	return nil
}

func validateExportOptions(opts ExportOptions) error {
	if opts.Merge && !opts.Apply {
		return fmt.Errorf("bubble: error: --merge is only valid together with --apply")
	}
	if opts.Merge {
		return fmt.Errorf("bubble: error: --merge is not available in this version of bubble yet. Use --apply, or write the patch with -o and apply it with `git apply --3way` yourself")
	}
	if opts.AllowDelete && !opts.Apply {
		return fmt.Errorf("bubble: error: --allow-delete is only valid together with --apply")
	}
	switch opts.Pending {
	case "", PendingApplied, PendingDropped:
	default:
		return fmt.Errorf("bubble: error: --pending takes %q or %q", PendingApplied, PendingDropped)
	}
	if opts.Pending != "" && (opts.Apply || opts.DryRun || opts.Output != "") {
		return fmt.Errorf("bubble: error: --pending only settles the last apply; it cannot be combined with --apply, --dry-run, -o or --stdout")
	}
	return nil
}

func ExportChanges(vmName string, cfg config.Config, projectDir string, opts ExportOptions) error {
	if err := validateExportOptions(opts); err != nil {
		return err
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
	if opts.Pending != "" {
		return withWorkspaceLock(cfg, func(workspaceLock) error {
			return settlePending(targets, multi, opts.Pending, infoW)
		})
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
	if err := resolveTargetPaths(vmName, cfg, targets); err != nil {
		return err
	}

	return withWorkspaceLock(cfg, func(lock workspaceLock) error {
		if err := refuseUnfinishedExportTargets(vmName, cfg, targets); err != nil {
			return err
		}
		var results []*builtExport
		defer func() {
			for _, r := range results {
				r.close()
			}
		}()
		for _, t := range targets {
			r, err := buildExportRetrying(lock, vmName, cfg, t, opts.NoUntracked, multi)
			if err != nil {
				if multi {
					return fmt.Errorf("repo %s: %w", t.name, err)
				}
				return err
			}
			results = append(results, r)
		}
		for _, r := range results {
			r.printNotes(os.Stderr, multi)
		}
		if opts.DryRun {
			printDryRun(infoW, results, multi)
			return nil
		}
		if opts.Apply {
			return applyExports(cfg, results, opts, infoW, multi)
		}
		for _, r := range results {
			printUnrecoverable(os.Stderr, r, multi, false)
		}
		if len(results) == 1 {
			if err := writeSingleExport(cfg, results[0], opts, infoW, multi); err != nil {
				return err
			}
			if opts.Repo == "" {
				written := []string{}
				if opts.Output == "" || opts.Output == "-" {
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
		return writeMultiExport(cfg, results, infoW)
	})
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

func repoFlag(t exportTarget, multi bool) string {
	if multi {
		return " --repo " + t.name
	}
	return ""
}

func noRecordError(t exportTarget) error {
	reset := "`bubble reset`"
	if t.added {
		reset = "`bubble reset --repo " + t.name + "`"
	}
	return fmt.Errorf("bubble: error: bubble has no record of what was copied into this sandbox, so it cannot tell the agent's changes from yours. %s copies the project in again and writes that record, but it discards every change in the sandbox that is not on the host. If the sandbox holds work you want, export it first with the bubble version that copied it in", reset)
}

func pendingError(t exportTarget, multi bool, m *copyrecord.Marker) error {
	flag := repoFlag(t, multi)
	return fmt.Errorf("bubble: error: the last apply of %s did not finish. The patch is %s. Either finish it by hand (or check it is fully applied) and run `bubble export%s --pending=applied`, or undo it with `git apply -R %s` where it applies, then run `bubble export%s --pending=dropped`",
		readout.Inline(t.hostDir), readout.Inline(m.Patch), flag, readout.Inline(m.Patch), flag)
}

func settlePending(targets []exportTarget, multi bool, mode string, w io.Writer) error {
	for _, t := range targets {
		rec, err := copyrecord.Open(t.recordDir)
		if errors.Is(err, copyrecord.ErrNoRecord) {
			fmt.Fprintf(w, "bubble: info: %s has no copy record, so nothing is pending\n", readout.Inline(t.hostDir))
			continue
		}
		if err != nil {
			return err
		}
		m, err := rec.ReadMarker()
		if err != nil {
			return err
		}
		if m != nil && m.Tree == rec.Tree {
			if err := rec.RemoveMarker(); err != nil {
				return err
			}
			fmt.Fprintf(w, "bubble: info: the last apply of %s had finished and was recorded; nothing was pending\n", readout.Inline(t.hostDir))
			continue
		}
		if m == nil {
			fmt.Fprintf(w, "bubble: info: no unfinished apply for %s\n", readout.Inline(t.hostDir))
			continue
		}
		if mode == PendingApplied {
			ws, err := rec.Workspace()
			if err != nil {
				return err
			}
			_, cerr := ws.Git(nil, "cat-file", "-e", m.Tree+"^{tree}")
			ws.Close()
			if cerr != nil {
				return fmt.Errorf("bubble: error: the copy record of %s lacks the tree of the unfinished apply, so bubble cannot mark it applied; `bubble export%s --pending=dropped` keeps the record as it was", readout.Inline(t.hostDir), repoFlag(t, multi))
			}
			if err := rec.Advance(m.Tree); err != nil {
				return err
			}
			if err := rec.RemoveMarker(); err != nil {
				return err
			}
			fmt.Fprintf(w, "bubble: info: %s: the last apply is marked as applied; the next export starts from it\n", readout.Inline(t.hostDir))
			continue
		}
		rec.DropPendingListing()
		if err := rec.RemoveMarker(); err != nil {
			return err
		}
		fmt.Fprintf(w, "bubble: info: %s: the last apply is marked as dropped; the next export starts from the copy as it was\n", readout.Inline(t.hostDir))
	}
	return nil
}

func buildExportRetrying(lock workspaceLock, vmName string, cfg config.Config, t exportTarget, noUntracked, multi bool) (*builtExport, error) {
	for attempt := 0; ; attempt++ {
		r, err := buildExport(lock, vmName, cfg, t, noUntracked, multi)
		if err == nil {
			return r, nil
		}
		if !errors.Is(err, errTreeMoved) {
			return nil, err
		}
		if attempt == 1 {
			last := ""
			if moved, ok := errors.AsType[*treeMovedError](err); ok && moved.name != "" {
				last = fmt.Sprintf(" The last one was %s; if nothing is writing it, check that the sandbox user can read it.", strconv.Quote(moved.name))
			}
			return nil, fmt.Errorf("bubble: error: the files in the sandbox kept changing while bubble read them, twice in a row, so nothing was written.%s Wait until the agent is idle, then export again", last)
		}
		slog.Debug("the sandbox changed during the export; reading it again", "repo", t.name)
	}
}

func printDryRun(w io.Writer, results []*builtExport, multi bool) {
	for _, r := range results {
		if multi {
			fmt.Fprintf(w, "bubble: info: repo %s:\n", r.target.name)
		}
		if len(r.patch) == 0 {
			fmt.Fprintln(w, "  no changes")
			continue
		}
		fmt.Fprintln(w, readout.Field(r.stat))
		if len(r.added) > 0 {
			fmt.Fprintf(w, "bubble: info: new files: %s\n", quoteNames(r.added))
		}
		printUnrecoverable(w, r, multi, false)
	}
}

func quoteNames(names []string) string {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = strconv.Quote(n)
	}
	return joinCapped(quoted)
}

func joinCapped(items []string) string {
	if len(items) <= maxNamedPaths {
		return strings.Join(items, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(items[:maxNamedPaths], ", "), len(items)-maxNamedPaths)
}

func printUnrecoverable(w io.Writer, r *builtExport, multi, refusing bool) {
	if len(r.unrecoverable) == 0 {
		return
	}
	of := ""
	if multi {
		of = " of repo " + r.target.name
	}
	verb := "warning: the patch" + of + " deletes"
	if refusing {
		verb = "error: the patch" + of + " would delete"
	}
	fmt.Fprintf(w, "bubble: %s files that git cannot bring back on the host:\n", verb)
	for i, u := range r.unrecoverable {
		if i == maxNamedPaths {
			fmt.Fprintf(w, "  and %d more\n", len(r.unrecoverable)-maxNamedPaths)
			break
		}
		fmt.Fprintf(w, "  %s (%s)\n", strconv.Quote(u.Name), u.State)
	}
}

func writeSingleExport(cfg config.Config, r *builtExport, opts ExportOptions, infoW io.Writer, multi bool) error {
	defaultPath := r.target.defaultPath
	patch := r.patch
	if opts.Output == "" || opts.Output == "-" {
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
	printExportSummary(infoW, r.summary())
	return nil
}

func writeMultiExport(cfg config.Config, results []*builtExport, infoW io.Writer) error {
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
	fmt.Fprintf(infoW, "bubble: info: one patch per writable repo exported to %s\n", cfg.OutputDir())
	printMultiSummary(infoW, cfg, results)
	return nil
}

func printMultiSummary(w io.Writer, cfg config.Config, results []*builtExport) {
	for _, r := range results {
		summary := r.summary()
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

func printExportSummary(w io.Writer, shortstat string) {
	if shortstat == "" {
		return
	}
	fmt.Fprintf(w, "bubble: info: %s\n", shortstat)
}
