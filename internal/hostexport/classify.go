package hostexport

import (
	"sort"
	"strings"
)

type Stamp struct {
	Sec  int64
	Nsec int32
}

type Entry struct {
	Kind  byte
	Mode  uint32
	Size  int64
	Mtime Stamp
	Ctime Stamp
	Name  string
}

func (e Entry) sameStat(o Entry) bool {
	return e.Kind == o.Kind && e.Mode == o.Mode && e.Size == o.Size && e.Mtime == o.Mtime && e.Ctime == o.Ctime
}

func (e Entry) GitMode() string {
	switch {
	case e.Kind == 'l':
		return ModeLink
	case e.Mode&0o100 != 0:
		return ModeExec
	default:
		return ModeFile
	}
}

const (
	KindUnreadable   byte = 'u'
	KindLockedFolder byte = 'n'
)

func (e Entry) exportable() bool {
	return e.Kind == 'f' || e.Kind == 'l' || e.Kind == KindUnreadable
}

func (e Entry) special() bool { return strings.IndexByte("pscb", e.Kind) >= 0 }

const (
	ModeFile = "100644"
	ModeExec = "100755"
	ModeLink = "120000"
)

type TreeEntry struct {
	Mode string
	ID   string
}

type Input struct {
	T0          map[string]TreeEntry
	Saved       map[string]Entry
	Listing     []Entry
	Hidden      func(name string) bool
	NewlyHidden func(name string) bool
	NoUntracked bool
}

type Plan struct {
	Unchanged        int
	Pull             []Entry
	DeleteCandidates []string
	New              []Entry
	IgnoredChanged   []Entry
	KeptByRules      []string
	HiddenNew        int
	NestedDirs       []string
	NestedEntries    int
	NestedBeside     []string
	Special          []string
	LeftOutUntracked []string
	LockedCopied     []string
	LockedNew        []string
	Listed           map[string]Entry
}

func ParentDirs(names func(yield func(string) bool)) map[string]struct{} {
	dirs := map[string]struct{}{}
	for name := range names {
		for i := strings.LastIndexByte(name, '/'); i > 0; i = strings.LastIndexByte(name[:i], '/') {
			if _, ok := dirs[name[:i]]; ok {
				break
			}
			dirs[name[:i]] = struct{}{}
		}
	}
	return dirs
}

func keysOf[V any](m map[string]V) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

func underAny(name string, dirs map[string]struct{}) bool {
	if len(dirs) == 0 {
		return false
	}
	for i := strings.LastIndexByte(name, '/'); i > 0; i = strings.LastIndexByte(name[:i], '/') {
		if _, ok := dirs[name[:i]]; ok {
			return true
		}
	}
	return false
}

func Classify(in Input) Plan {
	hidden := in.Hidden
	if hidden == nil {
		hidden = func(string) bool { return false }
	}
	newlyHidden := in.NewlyHidden
	if newlyHidden == nil {
		newlyHidden = func(string) bool { return false }
	}
	t0Dirs := ParentDirs(keysOf(in.T0))
	plan := Plan{Listed: make(map[string]Entry, len(in.Listing))}
	nested := map[string]struct{}{}
	for _, e := range in.Listing {
		if e.Kind != 'g' {
			continue
		}
		dir := strings.TrimSuffix(e.Name, "/.git")
		if _, beside := t0Dirs[dir]; beside {
			plan.NestedBeside = append(plan.NestedBeside, dir)
			continue
		}
		nested[dir] = struct{}{}
		plan.NestedDirs = append(plan.NestedDirs, dir)
	}
	for _, e := range in.Listing {
		if e.Kind == 'g' {
			continue
		}
		if underAny(e.Name, nested) {
			plan.NestedEntries++
			continue
		}
		plan.Listed[e.Name] = e
	}
	savedDirs := ParentDirs(keysOf(in.Saved))
	for name := range in.T0 {
		e, listed := plan.Listed[name]
		if newlyHidden(name) {
			saved, hasSaved := in.Saved[name]
			if !listed || (hasSaved && !saved.sameStat(e)) {
				plan.KeptByRules = append(plan.KeptByRules, name)
			}
			continue
		}
		if !listed || !e.exportable() {
			plan.DeleteCandidates = append(plan.DeleteCandidates, name)
			continue
		}
		if saved, ok := in.Saved[name]; ok && saved.sameStat(e) {
			plan.Unchanged++
			continue
		}
		plan.Pull = append(plan.Pull, e)
	}
	for name, e := range plan.Listed {
		if _, inT0 := in.T0[name]; inT0 || e.Kind == 'd' {
			if e.Kind == KindLockedFolder {
				plan.LockedCopied = append(plan.LockedCopied, name)
			}
			continue
		}
		if e.Kind == KindLockedFolder {
			_, held := t0Dirs[name]
			_, heldIgnored := savedDirs[name]
			switch {
			case held || heldIgnored:
				plan.LockedCopied = append(plan.LockedCopied, name)
			case hidden(name + "/"):
				plan.HiddenNew++
			case in.NoUntracked:
				plan.LeftOutUntracked = append(plan.LeftOutUntracked, name)
			default:
				plan.LockedNew = append(plan.LockedNew, name)
			}
			continue
		}
		if e.special() {
			plan.Special = append(plan.Special, name)
			continue
		}
		if saved, ok := in.Saved[name]; ok && saved.exportable() {
			if !saved.sameStat(e) {
				plan.IgnoredChanged = append(plan.IgnoredChanged, e)
			}
			continue
		}
		if hidden(name) {
			plan.HiddenNew++
			continue
		}
		if in.NoUntracked {
			plan.LeftOutUntracked = append(plan.LeftOutUntracked, name)
			continue
		}
		plan.New = append(plan.New, e)
	}
	sort.Slice(plan.Pull, func(i, k int) bool { return plan.Pull[i].Name < plan.Pull[k].Name })
	sort.Slice(plan.New, func(i, k int) bool { return plan.New[i].Name < plan.New[k].Name })
	sort.Slice(plan.IgnoredChanged, func(i, k int) bool { return plan.IgnoredChanged[i].Name < plan.IgnoredChanged[k].Name })
	sort.Strings(plan.DeleteCandidates)
	sort.Strings(plan.KeptByRules)
	sort.Strings(plan.NestedDirs)
	sort.Strings(plan.NestedBeside)
	sort.Strings(plan.Special)
	sort.Strings(plan.LeftOutUntracked)
	sort.Strings(plan.LockedCopied)
	sort.Strings(plan.LockedNew)
	return plan
}

func IsGitignore(name string) bool {
	return name == ".gitignore" || strings.HasSuffix(name, "/.gitignore")
}
