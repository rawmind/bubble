package vm

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"

	"bubble/internal/config"
	"bubble/internal/copyrecord"
	"bubble/internal/hostexport"
	"bubble/internal/readout"
)

const maxNamedPaths = 20

type builtExport struct {
	target        exportTarget
	rec           *copyrecord.Record
	ws            *copyrecord.Workspace
	t0            map[string]hostexport.TreeEntry
	t1            map[string]hostexport.TreeEntry
	t0Sizes       map[string]int64
	t1Tree        string
	changes       []hostexport.Change
	patch         []byte
	stat          string
	shortstat     string
	added         []string
	unrecoverable []hostexport.Unrecoverable
	newListing    []byte
	listingSaved  bool
	notes         []string
	warnings      []string
	hidden        func(name string) bool
	ruleFile      []hostexport.Change
}

func (r *builtExport) close() {
	if r.ws != nil {
		r.ws.Close()
		r.ws = nil
	}
}

func (r *builtExport) summary() string {
	return readout.Inline(strings.TrimSpace(r.shortstat))
}

func (r *builtExport) printNotes(w io.Writer, multi bool) {
	of := ""
	if multi {
		of = "repo " + r.target.name + ": "
	}
	for _, n := range r.notes {
		fmt.Fprintf(w, "bubble: note: %s%s\n", of, n)
	}
	for _, n := range r.warnings {
		fmt.Fprintf(w, "bubble: warning: %s%s\n", of, n)
	}
}

func openRecordFor(t exportTarget, multi bool) (*copyrecord.Record, error) {
	rec, err := copyrecord.Open(t.recordDir)
	if errors.Is(err, copyrecord.ErrNoRecord) {
		return nil, noRecordError(t)
	}
	if err != nil {
		return nil, err
	}
	m, err := rec.ReadMarker()
	if err != nil {
		return nil, err
	}
	if m != nil && m.Tree == rec.Tree {
		if err := rec.RemoveMarker(); err != nil {
			return nil, err
		}
		m = nil
	}
	if m != nil {
		return nil, pendingError(t, multi, m)
	}
	return rec, nil
}

func savedEntries(rec *copyrecord.Record) map[string]hostexport.Entry {
	raw, ok := rec.SavedListing()
	if !ok {
		return nil
	}
	entries, err := decodeListing(raw)
	if err != nil {
		return nil
	}
	saved := make(map[string]hostexport.Entry, len(entries))
	for _, e := range entries {
		saved[e.name] = toHostEntry(e)
	}
	return saved
}

func buildExport(lock workspaceLock, vmName string, cfg config.Config, t exportTarget, noUntracked, multi bool) (*builtExport, error) {
	rec, err := openRecordFor(t, multi)
	if err != nil {
		return nil, err
	}
	rec.SweepWorkspaces()
	ws, err := rec.Workspace()
	if err != nil {
		return nil, err
	}
	r := &builtExport{target: t, rec: rec, ws: ws}
	if err := r.build(lock, vmName, cfg, noUntracked); err != nil {
		r.close()
		return nil, err
	}
	return r, nil
}

func (r *builtExport) build(lock workspaceLock, vmName string, cfg config.Config, noUntracked bool) error {
	rec, ws, t := r.rec, r.ws, r.target
	t0, err := hostexport.LoadTree(ws, rec.Tree)
	if err != nil {
		return err
	}
	r.t0 = t0
	if r.t0Sizes, err = hostexport.BlobSizes(ws, rec.Tree); err != nil {
		return err
	}
	j, err := newJailSpec(vmName, cfg, t.vmPath)
	if err != nil {
		return err
	}
	listing, err := listCopy(lock, j)
	if err != nil {
		return err
	}
	entries := make([]hostexport.Entry, len(listing))
	for i, e := range listing {
		entries[i] = toHostEntry(e)
	}
	current, err := readBubbleIgnore(t.hostDir)
	if err != nil {
		return err
	}
	recordRules := hostexport.NewRuleSet(rec.BubbleIgnore)
	currentRules := hostexport.NewRuleSet(current.rulesInOrder())
	rulesChanged := !hostexport.SameRules(rec.BubbleIgnore, current.rulesInOrder())
	saved := savedEntries(rec)
	if saved == nil && len(t0) > 0 {
		r.notes = append(r.notes, "there is no saved list of the copied files, so every copied file was read from the sandbox; the next copy-in or --apply saves one")
	}
	r.hidden = func(name string) bool {
		return recordRules.Hides(name) || (rulesChanged && currentRules.Hides(name))
	}
	newlyHidden := func(name string) bool { return rulesChanged && currentRules.Hides(name) }
	plan := hostexport.Classify(hostexport.Input{
		T0:          t0,
		Saved:       saved,
		Listing:     entries,
		Hidden:      r.hidden,
		NewlyHidden: newlyHidden,
		NoUntracked: noUntracked,
	})

	letters, err := secondLook(lock, j, plan.DeleteCandidates)
	if err != nil {
		return err
	}
	changes := map[string]*hostexport.TreeEntry{}
	var specialGone []string
	for i, name := range plan.DeleteCandidates {
		switch letters[i] {
		case 'x', 'd':
			changes[name] = nil
		case 'o':
			changes[name] = nil
			specialGone = append(specialGone, name)
		default:
			return treeMoved(name, "a deleted file is back", "kind", string(letters[i]))
		}
	}

	var newGitignores, newOthers []hostexport.Entry
	for _, e := range plan.New {
		if hostexport.IsGitignore(e.Name) && e.Kind == 'f' {
			newGitignores = append(newGitignores, e)
		} else {
			newOthers = append(newOthers, e)
		}
	}
	var copiedGitignores, unreadRules []hostexport.Entry
	for _, e := range copiedGitignoresAbove(plan, t0, saved) {
		if e.Kind == hostexport.KindUnreadable {
			unreadRules = append(unreadRules, e)
		} else {
			copiedGitignores = append(copiedGitignores, e)
		}
	}
	for _, e := range newOthers {
		if e.Kind == hostexport.KindUnreadable && hostexport.IsGitignore(e.Name) {
			unreadRules = append(unreadRules, e)
		}
	}
	if err := refuseUnreadable(plan.Pull); err != nil {
		return err
	}
	budget := &pullBudget{known: r.t0Sizes, format: rec.ObjectFormat, copiedLinks: map[string]string{}}
	for name, e := range t0 {
		if e.Mode == hostexport.ModeLink && isGitSpecialLinkName(lastPart(name)) {
			budget.copiedLinks[name] = e.ID
		}
	}
	first := make([]string, 0, len(plan.Pull)+len(newGitignores)+len(copiedGitignores))
	for _, list := range [][]hostexport.Entry{plan.Pull, newGitignores, copiedGitignores} {
		for _, e := range list {
			first = append(first, e.Name)
		}
	}
	firstPulled, firstIDs, err := r.pull(lock, j, first, budget)
	if err != nil {
		return err
	}

	gitignores := map[string]string{}
	ruleSizes := map[string]int64{}
	for name, e := range t0 {
		if !hostexport.IsGitignore(name) {
			continue
		}
		if _, deleted := changes[name]; deleted {
			continue
		}
		mode, id, size := e.Mode, e.ID, r.t0Sizes[name]
		if p, ok := firstPulled[name]; ok {
			mode, id, size = p.mode, firstIDs[name], p.size
		}
		if mode != hostexport.ModeLink {
			gitignores[name], ruleSizes[name] = id, size
		}
	}
	for _, list := range [][]hostexport.Entry{newGitignores, copiedGitignores} {
		for _, e := range list {
			gitignores[e.Name], ruleSizes[e.Name] = firstIDs[e.Name], firstPulled[e.Name].size
		}
	}
	if err := refuseHugeRules(ruleSizes); err != nil {
		return err
	}
	var candidates []string
	for _, e := range newGitignores {
		candidates = append(candidates, e.Name)
	}
	for _, e := range newOthers {
		candidates = append(candidates, e.Name)
	}
	for _, e := range plan.IgnoredChanged {
		candidates = append(candidates, e.Name)
	}
	ignored, err := hostexport.IgnoredPaths(ws, hostexport.IgnoreSource{
		ExcludesFile: rec.Dir + "/excludes",
		Prefix:       rec.Prefix,
		Above:        rec.Above,
		Gitignores:   gitignores,
	}, candidates)
	if err != nil {
		return err
	}
	hostIgnored := map[string]bool{}
	if saved == nil && rec.Git {
		var onHost []string
		host := hostexport.NewHostNames(t.hostDir)
		for _, list := range [][]hostexport.Entry{newGitignores, newOthers} {
			for _, e := range list {
				if host.Has(e.Name) {
					onHost = append(onHost, e.Name)
				}
			}
		}
		for _, name := range plan.LeftOutUntracked {
			if host.Has(name) {
				onHost = append(onHost, name)
			}
		}
		names, err := copyrecord.HostIgnoredNames(t.hostDir, onHost)
		if err != nil {
			return fmt.Errorf("bubble: error: could not ask git which files the host ignores, so bubble cannot tell which copied files must stay out of the patch, and nothing was written: %s", readout.Inline(err.Error()))
		}
		for name := range names {
			hostIgnored[name] = true
		}
	}
	var copiedIgnored []string
	var second []string
	var unreadable []hostexport.Entry
	ignoredNew := 0
	for _, e := range newOthers {
		if ignored[e.Name] {
			ignoredNew++
			continue
		}
		if hostIgnored[e.Name] {
			copiedIgnored = append(copiedIgnored, e.Name)
			continue
		}
		second = append(second, e.Name)
		if e.Kind == hostexport.KindUnreadable {
			unreadable = append(unreadable, e)
		}
	}
	var unignored []string
	ignoredChanged := 0
	for _, e := range plan.IgnoredChanged {
		if ignored[e.Name] {
			ignoredChanged++
		} else {
			unignored = append(unignored, e.Name)
		}
	}
	if err := refuseUnreadable(unreadable); err != nil {
		return err
	}
	exported := slices.Clone(second)
	for _, e := range newGitignores {
		if !ignored[e.Name] && !hostIgnored[e.Name] {
			exported = append(exported, e.Name)
		}
	}
	if err := refuseUnreadable(rulesAbove(unreadRules, exported)); err != nil {
		return err
	}
	secondPulled, secondIDs, err := r.pull(lock, j, second, budget)
	if err != nil {
		return err
	}
	if err := checkParents(lock, j, plan.Listed, first, second); err != nil {
		return err
	}

	var symlinks []symlinkChange
	for _, e := range plan.Pull {
		p := firstPulled[e.Name]
		next := hostexport.TreeEntry{Mode: p.mode, ID: firstIDs[e.Name]}
		if next == t0[e.Name] {
			continue
		}
		changes[e.Name] = &next
		if p.mode == hostexport.ModeLink {
			symlinks = append(symlinks, symlinkChange{e.Name, p.target})
		}
	}
	addPulled := func(name string, p pulledFile, id string) {
		changes[name] = &hostexport.TreeEntry{Mode: p.mode, ID: id}
		r.added = append(r.added, name)
		if p.mode == hostexport.ModeLink {
			symlinks = append(symlinks, symlinkChange{name, p.target})
		}
	}
	for _, e := range newGitignores {
		if ignored[e.Name] {
			ignoredNew++
			continue
		}
		if hostIgnored[e.Name] {
			copiedIgnored = append(copiedIgnored, e.Name)
			continue
		}
		addPulled(e.Name, firstPulled[e.Name], firstIDs[e.Name])
	}
	for _, name := range second {
		addPulled(name, secondPulled[name], secondIDs[name])
	}

	r.t1 = make(map[string]hostexport.TreeEntry, len(t0)+len(r.added))
	for name, e := range t0 {
		r.t1[name] = e
	}
	var deleted []string
	for name, c := range changes {
		if c == nil {
			delete(r.t1, name)
			deleted = append(deleted, name)
		} else {
			r.t1[name] = *c
		}
	}
	if err := refuseFileOverFolder(r.t1); err != nil {
		return err
	}
	t1Tree, err := hostexport.BuildTree(ws, rec.ObjectFormat, rec.Tree, t0, changes)
	if err != nil {
		return err
	}
	r.t1Tree = t1Tree
	if err := hostexport.CheckAliases(r.t1, t0, r.added, deleted); err != nil {
		return err
	}
	if t1Tree != rec.Tree {
		r.changes, err = hostexport.NameStatus(ws, rec.Tree, t1Tree)
		if err != nil {
			return err
		}
		for _, c := range r.changes {
			if !strings.Contains(c.Name, "/") && hostexport.IsBubbleIgnore(c.Name) {
				r.ruleFile = append(r.ruleFile, c)
			}
		}
		if err := r.hostCheck().Check(r.changes); err != nil {
			return err
		}
		if err := r.guardDeletions(); err != nil {
			return err
		}
		if r.patch, err = hostexport.Diff(ws, rec.Tree, t1Tree, maxPatchBytes); err != nil {
			return err
		}
		if r.shortstat, err = hostexport.DiffStat(ws, rec.Tree, t1Tree, "--shortstat"); err != nil {
			return err
		}
		if r.stat, err = hostexport.DiffStat(ws, rec.Tree, t1Tree, "--stat"); err != nil {
			return err
		}
	}
	unread := map[string]bool{}
	for name := range t0 {
		if newlyHidden(name) {
			unread[name] = true
		}
	}
	for _, e := range plan.IgnoredChanged {
		unread[e.Name] = true
	}
	r.listingSaved = saved != nil
	r.newListing = encodeListing(keptListing(listing, r.t1, saved, unread, hostIgnored))
	sort.Strings(copiedIgnored)
	r.describe(plan, ignoredNew, ignoredChanged, unignored, copiedIgnored, specialGone, symlinks, rulesChanged)
	return nil
}

const (
	maxRuleFileBytes  = 1 << 20
	maxRuleTotalBytes = 64 << 20
)

func refuseHugeRules(sizes map[string]int64) error {
	var total int64
	for _, name := range slices.Sorted(maps.Keys(sizes)) {
		if sizes[name] > maxRuleFileBytes {
			return listingFail("the sandbox file %s is larger than %d MiB, the most bubble reads as git ignore rules; nothing was written", strconv.Quote(name), maxRuleFileBytes>>20)
		}
		total += sizes[name]
	}
	if total > maxRuleTotalBytes {
		return listingFail("the .gitignore files in the sandbox add up to more than %d MiB, the most bubble reads; nothing was written", maxRuleTotalBytes>>20)
	}
	return nil
}

func rulesAbove(rules []hostexport.Entry, names []string) []hostexport.Entry {
	var above []hostexport.Entry
	for _, e := range rules {
		dir := strings.TrimSuffix(e.Name, ".gitignore")
		if slices.ContainsFunc(names, func(name string) bool { return strings.HasPrefix(name, dir) }) {
			above = append(above, e)
		}
	}
	return above
}

func refuseFileOverFolder(t1 map[string]hostexport.TreeEntry) error {
	for _, name := range slices.Sorted(maps.Keys(t1)) {
		for i := strings.LastIndexByte(name, '/'); i > 0; i = strings.LastIndexByte(name[:i], '/') {
			if _, isFile := t1[name[:i]]; isFile {
				return listingFail("the patch would need %s to be a file and a folder at once: .bubbleignore on the host now hides a file that was copied in there, so that file stays as it was, while the sandbox has something else in its place (%s). Nothing was written. Rename %s in the sandbox, then export again", strconv.Quote(name[:i]), strconv.Quote(name), strconv.Quote(name[:i]))
			}
		}
	}
	return nil
}

func copiedGitignoresAbove(plan hostexport.Plan, t0 map[string]hostexport.TreeEntry, saved map[string]hostexport.Entry) []hostexport.Entry {
	if len(plan.New) == 0 && len(plan.IgnoredChanged) == 0 {
		return nil
	}
	dirs := hostexport.ParentDirs(func(yield func(string) bool) {
		for _, list := range [][]hostexport.Entry{plan.New, plan.IgnoredChanged} {
			for _, e := range list {
				if !yield(e.Name) {
					return
				}
			}
		}
	})
	names := []string{".gitignore"}
	for dir := range dirs {
		names = append(names, dir+"/.gitignore")
	}
	sort.Strings(names)
	var found []hostexport.Entry
	for _, name := range names {
		e, listed := plan.Listed[name]
		_, wasSaved := saved[name]
		_, inT0 := t0[name]
		if listed && wasSaved && !inT0 && (e.Kind == 'f' || e.Kind == hostexport.KindUnreadable) {
			found = append(found, e)
		}
	}
	return found
}

func (r *builtExport) hostCheck() hostexport.HostCheck {
	return hostexport.HostCheck{
		RepoDir:    r.target.hostDir,
		Format:     r.rec.ObjectFormat,
		CopiedDirs: r.copiedDirs(),
		T0:         r.t0,
		T1:         r.t1,
		Hidden:     r.hidden,
	}
}

func ruleFileVerb(status byte) string {
	switch status {
	case 'A':
		return "adds"
	case 'D':
		return "deletes"
	}
	return "changes"
}

func (r *builtExport) ruleFileChange() string {
	if len(r.ruleFile) == 0 {
		return ""
	}
	var parts []string
	for _, c := range r.ruleFile {
		part := ruleFileVerb(c.Status) + " " + BubbleIgnoreFileName
		if c.Name != BubbleIgnoreFileName {
			part += " (as " + strconv.Quote(c.Name) + ")"
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, " and ")
}

func (r *builtExport) pull(lock workspaceLock, j jailSpec, names []string, budget *pullBudget) (map[string]pulledFile, map[string]string, error) {
	if len(names) == 0 {
		return map[string]pulledFile{}, map[string]string{}, nil
	}
	im, err := hostexport.StartImport(r.ws)
	if err != nil {
		return nil, nil, err
	}
	pulled, err := pullFiles(lock, j, names, im, budget)
	if err != nil {
		im.Abort()
		return nil, nil, err
	}
	marks, err := im.Finish()
	if err != nil {
		return nil, nil, err
	}
	ids := make(map[string]string, len(pulled))
	for name, p := range pulled {
		ids[name] = marks[p.mark]
	}
	return pulled, ids, nil
}

func (r *builtExport) guardDeletions() error {
	var gone []string
	for _, c := range r.changes {
		if c.Status == 'D' {
			gone = append(gone, c.Name)
		}
	}
	var err error
	r.unrecoverable, err = hostexport.DeletionGuard(r.target.hostDir, r.rec.ObjectFormat, r.rec.Git, gone)
	return err
}

func (r *builtExport) copiedDirs() map[string]struct{} {
	dirs := hostexport.ParentDirs(func(yield func(string) bool) {
		for name := range r.t0 {
			if !yield(name) {
				return
			}
		}
	})
	for d := range r.rec.Dirs {
		dirs[d] = struct{}{}
	}
	return dirs
}

func keptListing(listing []listEntry, t1 map[string]hostexport.TreeEntry, saved map[string]hostexport.Entry, unread, hostIgnored map[string]bool) []listEntry {
	dirs := hostexport.ParentDirs(func(yield func(string) bool) {
		for name := range t1 {
			if !yield(name) {
				return
			}
		}
	})
	var kept []listEntry
	for _, e := range listing {
		if unread[e.name] {
			if old, ok := saved[e.name]; ok {
				kept = append(kept, fromHostEntry(old))
			}
			continue
		}
		_, inT1 := t1[e.name]
		_, isDir := dirs[e.name]
		_, wasSaved := saved[e.name]
		if inT1 || (e.kind == 'd' && isDir) || wasSaved || hostIgnored[e.name] {
			kept = append(kept, e)
		}
	}
	return kept
}

type symlinkChange struct {
	name   string
	target string
}

func (l symlinkChange) mayLeaveRepo() bool {
	return strings.HasPrefix(l.target, "/") || slices.Contains(strings.Split(l.target, "/"), "..")
}

func outsideLinksFirst(links []symlinkChange) []string {
	var first, rest []string
	for _, l := range links {
		text := strconv.Quote(l.name) + " -> " + strconv.Quote(l.target)
		if l.mayLeaveRepo() {
			first = append(first, text)
		} else {
			rest = append(rest, text)
		}
	}
	return append(first, rest...)
}

func (r *builtExport) describe(plan hostexport.Plan, ignoredNew, ignoredChanged int, unignored, copiedIgnored, specialGone []string, symlinks []symlinkChange, rulesChanged bool) {
	var left []string
	if plan.NestedEntries > 0 {
		left = append(left, fmt.Sprintf("%d in nested repos (%s)", plan.NestedEntries, quoteNames(plan.NestedDirs)))
	}
	if n := ignoredNew + ignoredChanged; n > 0 {
		left = append(left, fmt.Sprintf("%d ignored by git", n))
	}
	if plan.HiddenNew > 0 {
		left = append(left, fmt.Sprintf("%d matched by .bubbleignore", plan.HiddenNew))
	}
	if len(left) > 0 {
		r.notes = append(r.notes, "left out of the patch: "+strings.Join(left, ", "))
	}
	for _, dir := range plan.NestedBeside {
		r.warnings = append(r.warnings, fmt.Sprintf("the sandbox has a .git folder inside %s; it was left out, and the files beside it are exported as usual", strconv.Quote(dir)))
	}
	if len(plan.Special) > 0 {
		r.warnings = append(r.warnings, "special files (pipes, sockets, devices) are never exported: "+quoteNames(plan.Special))
	}
	if len(specialGone) > 0 {
		r.warnings = append(r.warnings, "these copied files are now special files (pipes, sockets, devices) in the sandbox, so the patch deletes them: "+quoteNames(specialGone))
	}
	if len(unignored) > 0 {
		r.warnings = append(r.warnings, "these files were copied in although git ignored them on the host, and the agent changed them; they are not in the patch: "+quoteNames(unignored))
	}
	if len(copiedIgnored) > 0 {
		r.warnings = append(r.warnings, "these files were copied in although git ignored them on the host, and the sandbox no longer ignores them; the host has them, so they are not in the patch: "+quoteNames(copiedIgnored))
	}
	if change := r.ruleFileChange(); change != "" {
		r.warnings = append(r.warnings, "the patch "+change+"; once that is on the host, the next copy into the sandbox follows the new rules, so files that are hidden from the agent today may be copied in. Read that part of the patch before you apply it")
	}
	if len(plan.LeftOutUntracked) > 0 {
		r.warnings = append(r.warnings, fmt.Sprintf("%d new file(s) were left out because of --no-untracked: %s", len(plan.LeftOutUntracked), quoteNames(plan.LeftOutUntracked)))
	}
	if rulesChanged {
		msg := ".bubbleignore changed since the copy, so files that either version hides stay out of the patch"
		if len(plan.KeptByRules) > 0 {
			msg += "; the agent changed these, and they are not in the patch: " + quoteNames(plan.KeptByRules)
		}
		r.notes = append(r.notes, msg+". After this export, `bubble run --sync` brings the sandbox in line with the new rules; it copies the host over the sandbox, so it discards whatever the sandbox has that the host does not")
	}
	if len(symlinks) > 0 {
		r.notes = append(r.notes, "the patch adds or changes symlinks: "+joinCapped(outsideLinksFirst(symlinks)))
	}
	if r.rec.HostCommit != "" && len(r.patch) > 0 {
		if head, err := hostGitHEAD(r.target.hostDir); err == nil && head != r.rec.HostCommit {
			r.notes = append(r.notes, fmt.Sprintf("the host moved from commit %.12s to %.12s since the copy; the patch is against the files as they were copied", r.rec.HostCommit, head))
		}
	}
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
