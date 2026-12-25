package export

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"bubble/internal/copyrecord"
	"bubble/internal/hostexport"
	"bubble/internal/readout"
)

type hostComparison struct {
	ws     *copyrecord.Workspace
	rec    *copyrecord.Record
	dir    string
	before map[string]hostexport.TreeEntry
	held   map[string]*hostexport.TreeEntry
	behind []string
	other  []string
}

func compareWithHost(ws *copyrecord.Workspace, rec *copyrecord.Record, dir, tree string) (*hostComparison, error) {
	before, err := hostexport.LoadTree(ws, rec.Tree)
	if err != nil {
		return nil, err
	}
	after, err := hostexport.LoadTree(ws, tree)
	if err != nil {
		return nil, err
	}
	changes, err := hostexport.NameStatus(ws, rec.Tree, tree)
	if err != nil {
		return nil, err
	}
	c := &hostComparison{ws: ws, rec: rec, dir: dir, before: before, held: map[string]*hostexport.TreeEntry{}}
	host := hostexport.NewHostNames(dir)
	for _, change := range changes {
		name := change.Name
		var old, next *hostexport.TreeEntry
		if e, ok := before[name]; ok {
			old = &e
		}
		if e, ok := after[name]; ok {
			next = &e
		}
		state := hostexport.HostState(dir, rec.ObjectFormat, name, old, next)
		switch {
		case next == nil && !host.Has(name):
			c.held[name] = nil
		case old == nil && !host.Has(name):
			c.behind = append(c.behind, name)
		case state == "new":
			c.held[name] = next
		case state == "other" && next != nil && c.onlyLineEndingsDiffer(name, next):
			c.held[name] = next
		case state == "other":
			c.other = append(c.other, name)
		default:
			c.behind = append(c.behind, name)
		}
	}
	return c, nil
}

func (c *hostComparison) onlyLineEndingsDiffer(name string, next *hostexport.TreeEntry) bool {
	mode, _, _ := strings.Cut(hostexport.HostMark(c.dir, c.rec.ObjectFormat, name), " ")
	if mode != next.Mode || !strings.HasPrefix(mode, "100") {
		return false
	}
	onHost, err := os.ReadFile(filepath.Join(c.dir, filepath.FromSlash(name)))
	if err != nil {
		return false
	}
	inPatch, err := c.ws.Git(nil, "cat-file", "blob", next.ID)
	if err != nil {
		return false
	}
	crlf, lf := []byte("\r\n"), []byte("\n")
	if !bytes.Equal(bytes.ReplaceAll(onHost, crlf, lf), bytes.ReplaceAll(inPatch, crlf, lf)) {
		return false
	}
	tree, err := hostexport.BuildTree(c.ws, c.rec.ObjectFormat, c.rec.Tree, c.before, map[string]*hostexport.TreeEntry{name: next})
	if err != nil {
		return false
	}
	patch, err := hostexport.Diff(c.ws, c.rec.Tree, tree, maxPatchBytes)
	if err != nil {
		return false
	}
	_, err = applyOnHost(c.dir, patch, "--reverse", "--check")
	return err == nil
}

func compareWrittenPatch(rec *copyrecord.Record, dir string, use func(copyrecord.WrittenPatch, *hostComparison) error) (found bool, err error) {
	written, ok := rec.WrittenPatch()
	if !ok {
		return false, nil
	}
	ws, err := rec.Workspace()
	if err != nil {
		return true, err
	}
	defer ws.Close()
	if err := ws.LoadWrittenPatch(); err != nil {
		return true, fmt.Errorf("bubble: error: could not read the last patch from the copy record: %w", err)
	}
	c, err := compareWithHost(ws, rec, dir, written.Tree)
	if err != nil {
		return true, err
	}
	return true, use(written, c)
}

func hostHoldsWrittenPatch(rec *copyrecord.Record, dir string) (some, all bool) {
	_, err := compareWrittenPatch(rec, dir, func(_ copyrecord.WrittenPatch, c *hostComparison) error {
		some = len(c.held) > 0
		all = some && len(c.behind) == 0 && len(c.other) == 0
		return nil
	})
	if err != nil {
		slog.Debug("could not compare the last patch with the host", "err", err)
	}
	return some, all
}

func rememberPatches(w io.Writer, results []*builtExport, multi bool) {
	for _, r := range results {
		if len(r.patch) == 0 {
			continue
		}
		if some, _ := hostHoldsWrittenPatch(r.rec, r.target.hostDir); some {
			fmt.Fprintf(w, "bubble: warning: %s already holds changes of an earlier patch that are not recorded, and this patch may hold them again, so it may not apply. Run `bubble export%s --pending=applied`, then export again\n", readout.Inline(r.target.hostDir), repoFlag(r.target, multi))
			continue
		}
		if err := r.rec.SaveWrittenPatch(r.ws, r.t1Tree, r.newListing); err != nil {
			_ = r.rec.DropWrittenPatch()
			fmt.Fprintf(w, "bubble: warning: could not remember this patch (%s), so if you apply it by hand, bubble cannot record that\n", readout.Inline(err.Error()))
		}
	}
}

func settlePending(targets []exportTarget, multi bool, mode string, w io.Writer) error {
	var failed []error
	for _, t := range targets {
		if err := settleTarget(t, multi, mode, w); err != nil {
			if multi {
				err = fmt.Errorf("repo %s: %w", t.name, err)
			}
			failed = append(failed, err)
		}
	}
	return errors.Join(failed...)
}

func settleTarget(t exportTarget, multi bool, mode string, w io.Writer) error {
	where := readout.Inline(t.hostDir)
	rec, err := copyrecord.Open(t.recordDir)
	if errors.Is(err, copyrecord.ErrNoRecord) {
		fmt.Fprintf(w, "bubble: info: %s has no copy record, so nothing is pending\n", where)
		return nil
	}
	if err != nil {
		return err
	}
	rec.SweepWorkspaces()
	m, err := rec.ReadMarker()
	if err != nil {
		return err
	}
	switch {
	case m == nil && mode == PendingApplied:
		return recordHandApplied(rec, t, w)
	case m == nil:
		fmt.Fprintf(w, "bubble: info: no unfinished apply for %s\n", where)
		return nil
	case m.Tree == rec.Tree:
		if err := rec.RemoveMarker(); err != nil {
			return err
		}
		fmt.Fprintf(w, "bubble: info: the last apply of %s had finished and was recorded; nothing was pending\n", where)
		return nil
	case mode == PendingApplied:
		return finishApply(rec, t, m, multi, w)
	}
	rec.DropPendingListing()
	if err := rec.RemoveMarker(); err != nil {
		return err
	}
	fmt.Fprintf(w, "bubble: info: %s: the last apply is marked as dropped; the next export starts from the copy as it was\n", where)
	return nil
}

func finishApply(rec *copyrecord.Record, t exportTarget, m *copyrecord.Marker, multi bool, w io.Writer) error {
	where, flag := readout.Inline(t.hostDir), repoFlag(t, multi)
	ws, err := rec.Workspace()
	if err != nil {
		return err
	}
	defer ws.Close()
	if _, err := ws.Git(nil, "cat-file", "-e", m.Tree+"^{tree}"); err != nil {
		return fmt.Errorf("bubble: error: the copy record of %s lacks the tree of the unfinished apply, so bubble cannot mark it applied; `bubble export%s --pending=dropped` keeps the record as it was", where, flag)
	}
	c, err := compareWithHost(ws, rec, t.hostDir, m.Tree)
	if err != nil {
		return err
	}
	if len(c.behind) > 0 {
		return fmt.Errorf("bubble: error: %s does not hold these changes of the last apply, so it was not marked as applied: %s. The patch is %s. Finish it by hand and run this again, or undo what it changed and run `bubble export%s --pending=dropped`", where, quoteNames(c.behind), readout.Inline(m.Patch), flag)
	}
	if err := rec.Advance(m.Tree); err != nil {
		return err
	}
	if err := rec.RemoveMarker(); err != nil {
		return err
	}
	if len(c.other) > 0 {
		fmt.Fprintf(w, "bubble: warning: %s: these files on the host differ from the patch. bubble takes them as merged by hand, and the next export does not hold the sandbox's version again: %s. That version is in %s\n", where, quoteNames(c.other), readout.Inline(m.Patch))
	}
	fmt.Fprintf(w, "bubble: info: %s: the last apply is marked as applied; the next export starts from it\n", where)
	return nil
}

func warnDiffering(w io.Writer, where string, names []string) {
	if len(names) == 0 {
		return
	}
	fmt.Fprintf(w, "bubble: warning: %s: these files on the host match neither the copy nor the last patch, so they were not recorded, and the next patch may not apply to them: %s. Move your version aside, put back the file as it was before the patch (for a new file, nothing), run `bubble export --apply`, then merge your version in\n", where, quoteNames(names))
}

func recordHandApplied(rec *copyrecord.Record, t exportTarget, w io.Writer) error {
	where := readout.Inline(t.hostDir)
	found, err := compareWrittenPatch(rec, t.hostDir, func(written copyrecord.WrittenPatch, c *hostComparison) error {
		left := slices.Concat(c.behind, c.other)
		slices.Sort(left)
		if len(c.held) == 0 {
			fmt.Fprintf(w, "bubble: info: no unfinished apply for %s, and it holds none of the changes of the last patch, so nothing was recorded\n", where)
			warnDiffering(w, where, c.other)
			return nil
		}
		tree, listing := written.Tree, written.Listing
		if len(left) > 0 {
			var err error
			if tree, err = hostexport.BuildTree(c.ws, rec.ObjectFormat, rec.Tree, c.before, c.held); err != nil {
				return err
			}
			listing = listingWithout(listing, savedEntries(rec), left)
		}
		if err := c.ws.Keep(); err != nil {
			return fmt.Errorf("bubble: error: could not store the applied files in the copy record, so nothing was recorded: %w", err)
		}
		if err := rec.SavePendingListing(tree, listing); err != nil {
			return fmt.Errorf("bubble: error: could not prepare the copy record, so nothing was recorded: %w", err)
		}
		if err := rec.Advance(tree); err != nil {
			return err
		}
		fmt.Fprintf(w, "bubble: info: %s: recorded %d change(s) of the last patch that the host holds; the next export starts from them\n", where, len(c.held))
		if len(c.behind) > 0 {
			fmt.Fprintf(w, "bubble: info: %s: the host does not hold these changes of the last patch, so they stay in the next export: %s\n", where, quoteNames(c.behind))
		}
		warnDiffering(w, where, c.other)
		return nil
	})
	if err == nil && !found {
		fmt.Fprintf(w, "bubble: info: no unfinished apply for %s, and bubble wrote no patch for it since the last copy or apply, so nothing was recorded\n", where)
	}
	return err
}

func listingWithout(raw []byte, saved map[string]hostexport.Entry, left []string) []byte {
	entries, err := decodeListing(raw)
	if err != nil {
		return encodeListing(nil)
	}
	skip := map[string]bool{}
	for _, name := range left {
		skip[name] = true
	}
	kept := slices.DeleteFunc(entries, func(e listEntry) bool { return skip[e.name] })
	for _, name := range slices.Sorted(maps.Keys(skip)) {
		if old, ok := saved[name]; ok {
			kept = append(kept, fromHostEntry(old))
		}
	}
	slices.SortFunc(kept, func(a, b listEntry) int { return strings.Compare(a.name, b.name) })
	return encodeListing(kept)
}
