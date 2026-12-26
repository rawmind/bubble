package export

import (
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"bubble/internal/config"
	"bubble/internal/copyrecord"
	"bubble/internal/hostexport"
	"bubble/internal/readout"
)

func applyExports(cfg config.Config, results []*builtExport, opts Options, infoW io.Writer, multi bool) error {
	var pending []*builtExport
	for _, r := range results {
		if len(r.patch) > 0 {
			pending = append(pending, r)
		}
	}
	for _, r := range results {
		if len(r.patch) == 0 && !r.listingSaved {
			if err := r.rec.SaveListing(r.newListing); err != nil {
				WarnNoListing(opts.notes(), err)
			}
		}
	}
	if len(pending) == 0 {
		if err := saveAppliedPatches(cfg, results, opts); err != nil {
			return err
		}
		fmt.Fprintln(infoW, "bubble: info: no changes found to export — nothing was applied")
		return nil
	}
	repoArg := ""
	if opts.Repo != "" {
		repoArg = " --repo " + opts.Repo
	}
	for _, r := range pending {
		if _, all := hostHoldsWrittenPatch(r.rec, r.target.hostDir); all {
			return fmt.Errorf("bubble: error: nothing was applied, because %s already holds the last patch bubble wrote, and that is not recorded yet. Run `bubble export%s --pending=applied`, then apply again", readout.Inline(r.target.hostDir), repoFlag(r.target, multi))
		}
		if change := r.ruleFileChange(); change != "" {
			of := ""
			if multi {
				of = " of repo " + r.target.name
			}
			return fmt.Errorf("bubble: error: nothing was applied, because the patch%s %s, the file that decides what bubble copies into the sandbox. Write the patch with `bubble export%s -o <file>`, review it, apply it by hand with `git apply <file>`, and then run `bubble export%s --pending=applied`, so that later exports start from it", of, change, repoFlag(r.target, multi), repoFlag(r.target, multi))
		}
	}
	if !opts.AllowDelete {
		refused := false
		for _, r := range pending {
			if len(r.unrecoverable) > 0 {
				printUnrecoverable(opts.notes(), r, multi, true)
				refused = true
			}
		}
		if refused {
			return fmt.Errorf("bubble: error: nothing was applied, because the patch deletes files that git cannot bring back on the host. Write the patch with `bubble export%s` to review it, or run `bubble export%s --apply --allow-delete` to apply it anyway", repoArg, repoArg)
		}
	}
	if err := saveAppliedPatches(cfg, results, opts); err != nil {
		return err
	}
	var refusals []string
	for _, r := range pending {
		label := ""
		if multi {
			label = "repo " + r.target.name + ": "
		}
		if err := r.hostCheck().Check(r.changes); err != nil {
			refusals = append(refusals, label+strings.TrimPrefix(err.Error(), "bubble: error: "))
			continue
		}
		if !opts.AllowDelete {
			if err := r.guardDeletions(); err != nil {
				return err
			}
			if len(r.unrecoverable) > 0 {
				printUnrecoverable(opts.notes(), r, multi, true)
				refusals = append(refusals, label+"the patch now deletes files that git cannot bring back on the host (see above); run `bubble export"+repoArg+" --apply --allow-delete` to apply anyway")
				continue
			}
		}
		if out, err := applyOnHost(r.target.hostDir, r.patch, "--check"); err != nil {
			names := make([]string, 0, len(r.changes))
			for _, c := range r.changes {
				names = append(names, c.Name)
			}
			refusals = append(refusals, label+readout.Field(strings.TrimSpace(string(out)))+hostexport.AttributeHint(r.target.hostDir, names)+r.handAppliedHint(multi))
		}
	}
	if len(refusals) > 0 {
		rememberPatches(opts.notes(), pending, multi)
		return fmt.Errorf("bubble: error: cannot apply cleanly — no host repo was changed. The patches are saved in %s:\n%s", cfg.OutputDir(), strings.Join(refusals, "\n"))
	}
	var applied []string
	for i, r := range pending {
		if err := r.ws.Keep(); err != nil {
			return fmt.Errorf("bubble: error: could not store the new files in the copy record, so nothing more was applied: %w", err)
		}
		if err := r.rec.SavePendingListing(r.t1Tree, r.newListing); err != nil {
			return fmt.Errorf("bubble: error: could not prepare the copy record, so nothing more was applied: %w", err)
		}
		if err := r.rec.WriteMarker(r.t1Tree, r.target.defaultPath); err != nil {
			return fmt.Errorf("bubble: error: could not write the apply marker, so nothing more was applied: %w", err)
		}
		before := r.hostMarks()
		out, err := applyOnHost(r.target.hostDir, r.patch)
		if err == nil {
			if left := r.notLanded(before); len(left) > 0 {
				out, err = []byte("git reported success, but these paths do not hold the patch's version: "+quoteNames(left)+hostexport.AttributeHint(r.target.hostDir, left)), fmt.Errorf("apply did not land")
			}
		}
		if err != nil {
			var rest []string
			for _, left := range pending[i+1:] {
				rest = append(rest, left.target.name)
			}
			rememberPatches(opts.notes(), pending[i+1:], multi)
			flag := repoFlag(r.target, multi)
			return fmt.Errorf("bubble: error: applying the patch to %s failed part way: %s\n%s\nbubble: the patch is %s. Finish it by hand and run `bubble export%s --pending=applied`, or undo what it changed (`git apply -R` where it applies) and run `bubble export%s --pending=dropped`. Applied before it: %s; not applied: %s",
				readout.Inline(r.target.hostDir), readout.Field(strings.TrimSpace(string(out))), r.hostStates(), readout.Inline(r.target.defaultPath), flag, flag, listOrNone(applied), listOrNone(rest))
		}
		if err := r.rec.Advance(r.t1Tree); err != nil {
			return fmt.Errorf("%w. The patch was applied; run `bubble export%s --pending=applied` to record that", err, repoFlag(r.target, multi))
		}
		if err := r.rec.RemoveMarker(); err != nil {
			return err
		}
		applied = append(applied, r.target.name)
	}
	if multi {
		fmt.Fprintf(infoW, "bubble: info: changes applied to the host working trees (unstaged, not committed); the patches are also in %s\n", cfg.OutputDir())
		printRepoSummaries(infoW, cfg, results)
		return nil
	}
	fmt.Fprintf(infoW, "bubble: info: changes applied to the host working tree (unstaged, not committed); the patch is also at %s\n", pending[0].target.defaultPath)
	printExportSummary(infoW, pending[0].summary())
	return nil
}

func (r *builtExport) handAppliedHint(multi bool) string {
	if some, _ := hostHoldsWrittenPatch(r.rec, r.target.hostDir); !some {
		return ""
	}
	return fmt.Sprintf("\nThe host already holds some changes of the last patch bubble wrote. Run `bubble export%s --pending=applied` to record them, then export again", repoFlag(r.target, multi))
}

func saveAppliedPatches(cfg config.Config, results []*builtExport, opts Options) error {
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
	if opts.Repo == "" {
		removeStalePatches(cfg, written)
	}
	return nil
}

func (r *builtExport) entries(name string) (before, after *hostexport.TreeEntry) {
	if e, ok := r.t0[name]; ok {
		before = &e
	}
	if e, ok := r.t1[name]; ok {
		after = &e
	}
	return before, after
}

func (r *builtExport) hostMarks() map[string]string {
	marks := make(map[string]string, len(r.changes))
	for _, c := range r.changes {
		marks[c.Name] = hostexport.HostMark(r.target.hostDir, r.rec.ObjectFormat, c.Name)
	}
	return marks
}

func (r *builtExport) notLanded(marksBefore map[string]string) []string {
	var left, inexact []string
	for _, c := range r.changes {
		before, after := r.entries(c.Name)
		mark := hostexport.HostMark(r.target.hostDir, r.rec.ObjectFormat, c.Name)
		switch {
		case hostexport.MarkState(mark, before, after) == "new":
		case mark == marksBefore[c.Name], mark == hostexport.MarkUnreadable, (mark == hostexport.MarkMissing) != (after == nil):
			left = append(left, c.Name)
		default:
			inexact = append(inexact, c.Name)
		}
	}
	if len(left) == 0 && len(inexact) > 0 {
		if _, err := applyOnHost(r.target.hostDir, r.patch, "--reverse", "--check"); err != nil {
			return inexact
		}
	}
	return left
}

func (r *builtExport) alreadyOnHost() bool {
	exact := true
	for _, c := range r.changes {
		before, after := r.entries(c.Name)
		switch hostexport.HostState(r.target.hostDir, r.rec.ObjectFormat, c.Name, before, after) {
		case "new":
		case "other":
			exact = false
		default:
			return false
		}
	}
	if exact {
		return true
	}
	_, err := applyOnHost(r.target.hostDir, r.patch, "--reverse", "--check")
	return err == nil
}

func (r *builtExport) hostStates() string {
	var lines []string
	for i, c := range r.changes {
		if i == maxNamedPaths {
			lines = append(lines, fmt.Sprintf("  and %d more", len(r.changes)-maxNamedPaths))
			break
		}
		before, after := r.entries(c.Name)
		state := hostexport.HostState(r.target.hostDir, r.rec.ObjectFormat, c.Name, before, after)
		lines = append(lines, fmt.Sprintf("  %s: %s", strconv.Quote(c.Name), state))
	}
	return "bubble: what the host holds now, per path (old = as copied in, new = as in the patch):\n" + strings.Join(lines, "\n")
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

func printRepoSummaries(w io.Writer, cfg config.Config, results []*builtExport) {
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
