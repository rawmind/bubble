package export

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"bubble/internal/config"
	"bubble/internal/copyrecord"
	"bubble/internal/readout"
)

const defaultOutputDirPerm = 0o700

const patchFilePerm = 0o600

const maxPatchBytes = 1 << 30

const (
	PendingApplied = "applied"
	PendingDropped = "dropped"
)

type Options struct {
	Apply       bool
	DryRun      bool
	Merge       bool
	NoUntracked bool
	AllowDelete bool
	Pending     string
	Output      string
	Repo        string
	InfoWriter  io.Writer
	NoteWriter  io.Writer
}

func (o Options) notes() io.Writer {
	if o.NoteWriter == nil {
		return os.Stderr
	}
	return o.NoteWriter
}

var runHostGitApply = func(projectDir string, patch []byte, args ...string) ([]byte, error) {
	full := append([]string{"-C", projectDir, "apply"}, args...)
	cmd := exec.Command("git", append(full, "-")...)
	cmd.Env = copyrecord.HostGitEnv()
	cmd.Stdin = bytes.NewReader(patch)
	return cmd.CombinedOutput()
}

var lookupHostGit = exec.LookPath

func checkHostGitAvailable() error {
	if _, err := lookupHostGit("git"); err != nil {
		return fmt.Errorf("bubble: error: git not found on PATH — install it (e.g. via Xcode Command Line Tools: `xcode-select --install`) before running bubble export")
	}
	return nil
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

type Reader func(stdin []byte, script string, consume func(io.Reader) error) error

type exportTarget struct {
	name        string
	added       bool
	hostDir     string
	defaultPath string
	recordDir   string
	read        Reader
}

func validateExportOptions(opts Options) error {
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
		return fmt.Errorf("bubble: error: --pending only records what was applied; it cannot be combined with --apply, --dry-run, -o or --stdout")
	}
	return nil
}

func runExport(cfg config.Config, targets []exportTarget, multi bool, opts Options, infoW io.Writer) error {
	var results []*builtExport
	defer func() {
		for _, r := range results {
			r.close()
		}
	}()
	for _, t := range targets {
		r, err := buildExportRetrying(t, opts.NoUntracked, multi)
		if err != nil {
			if multi {
				return fmt.Errorf("repo %s: %w", t.name, err)
			}
			return err
		}
		results = append(results, r)
	}
	for _, r := range results {
		r.printNotes(opts.notes(), multi)
	}
	if opts.DryRun {
		printDryRun(infoW, results, multi)
		return nil
	}
	if opts.Apply {
		return applyExports(cfg, results, opts, infoW, multi)
	}
	for _, r := range results {
		printUnrecoverable(opts.notes(), r, multi, false)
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
		rememberPatches(opts.notes(), results, multi)
		return nil
	}
	if err := writeMultiExport(cfg, results, infoW); err != nil {
		return err
	}
	rememberPatches(opts.notes(), results, multi)
	return nil
}

func buildExportRetrying(t exportTarget, noUntracked, multi bool) (*builtExport, error) {
	for attempt := 0; ; attempt++ {
		r, err := buildExport(t, noUntracked, multi)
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

func writeSingleExport(cfg config.Config, r *builtExport, opts Options, infoW io.Writer, multi bool) error {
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
	printRepoSummaries(infoW, cfg, results)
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

func printExportSummary(w io.Writer, shortstat string) {
	if shortstat == "" {
		return
	}
	fmt.Fprintf(w, "bubble: info: %s\n", shortstat)
}
