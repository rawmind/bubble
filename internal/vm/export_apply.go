package vm

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"bubble/internal/config"
	"bubble/internal/hostexport"
	"bubble/internal/readout"
)

func applyExports(cfg config.Config, results []*builtExport, opts ExportOptions, infoW io.Writer, multi bool) error {
	var pending []*builtExport
	for _, r := range results {
		if len(r.patch) > 0 {
			pending = append(pending, r)
		}
	}
	if len(pending) == 0 {
		fmt.Fprintln(infoW, "bubble: info: no changes found to export — nothing was applied")
		return nil
	}
	for _, r := range pending {
		if change := r.ruleFileChange(); change != "" {
			of := ""
			if multi {
				of = " of repo " + r.target.name
			}
			return fmt.Errorf("bubble: error: nothing was applied, because the patch%s %s, the file that decides what bubble copies into the sandbox. Write the patch with `bubble export -o <file>`, review it, and apply it by hand with `git apply <file>`", of, change)
		}
	}
	if !opts.AllowDelete {
		refused := false
		for _, r := range pending {
			if len(r.unrecoverable) > 0 {
				printUnrecoverable(os.Stderr, r, multi, true)
				refused = true
			}
		}
		if refused {
			return fmt.Errorf("bubble: error: nothing was applied, because the patch deletes files that git cannot bring back on the host. Write the patch with `bubble export -o <file>` to review it, or run `bubble export --apply --allow-delete` to apply it anyway")
		}
	}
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
				printUnrecoverable(os.Stderr, r, multi, true)
				refusals = append(refusals, label+"the patch now deletes files that git cannot bring back on the host (see above); run `bubble export --apply --allow-delete` to apply anyway")
				continue
			}
		}
		if out, err := applyOnHost(r.target.hostDir, r.patch, "--check"); err != nil {
			names := make([]string, 0, len(r.changes))
			for _, c := range r.changes {
				names = append(names, c.Name)
			}
			refusals = append(refusals, label+readout.Field(strings.TrimSpace(string(out)))+hostexport.AttributeHint(r.target.hostDir, names))
		}
	}
	if len(refusals) > 0 {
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
		printMultiSummary(infoW, cfg, results)
		return nil
	}
	fmt.Fprintf(infoW, "bubble: info: changes applied to the host working tree (unstaged, not committed); the patch is also at %s\n", pending[0].target.defaultPath)
	printExportSummary(infoW, pending[0].summary())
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

var refuseUnexportedRepoChanges = func(vmName string, cfg config.Config, repo config.Repo, refusal, remedy string) error {
	only := cfg
	only.AddedRepos = []config.Repo{repo}
	states, err := probeAddedRepos(vmName, only)
	if err != nil {
		return err
	}
	if addedRepoNeedsCopy(repo, states[repo.Name]) {
		return nil
	}
	targets := []exportTarget{{name: repo.Name, added: true, hostDir: repo.Path, defaultPath: cfg.RepoPatchFilePath(repo.Name), recordDir: copyRecordDir(cfg, copyRecordKey(repo.Name))}}
	if err := resolveTargetPaths(vmName, cfg, targets); err != nil {
		return err
	}
	var patch []byte
	var summary string
	onHost := false
	err = withWorkspaceLock(cfg, func(lock workspaceLock) error {
		r, err := buildExportRetrying(lock, vmName, cfg, targets[0], false, true)
		if err != nil {
			return err
		}
		defer r.close()
		patch, summary = r.patch, r.summary()
		onHost = r.alreadyOnHost()
		return nil
	})
	if err != nil {
		return fmt.Errorf("%s: could not check it for changes (%s) — %s", refusal, readout.Inline(lastLine(strings.TrimPrefix(err.Error(), "bubble: error: "))), remedy)
	}
	if len(patch) == 0 {
		return nil
	}
	if onHost {
		return nil
	}
	if summary == "" {
		summary = "new files"
	}
	return fmt.Errorf("%s (%s) — %s", refusal, summary, remedy)
}
