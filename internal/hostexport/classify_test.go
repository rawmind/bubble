package hostexport

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func file(name string, size int64, sec int64) Entry {
	return Entry{Kind: 'f', Mode: 0o644, Size: size, Mtime: Stamp{Sec: sec}, Ctime: Stamp{Sec: sec}, Name: name}
}

func classifyFixture() Input {
	return Input{
		T0: map[string]TreeEntry{
			"same.txt":     {Mode: ModeFile, ID: "a"},
			"edited.txt":   {Mode: ModeFile, ID: "b"},
			"gone.txt":     {Mode: ModeFile, ID: "c"},
			"now-dir":      {Mode: ModeFile, ID: "d"},
			"src/keep.go":  {Mode: ModeFile, ID: "e"},
			"pipe":         {Mode: ModeFile, ID: "f"},
			"hidden/x.txt": {Mode: ModeFile, ID: "g"},
		},
		Saved: map[string]Entry{
			"same.txt":            file("same.txt", 1, 10),
			"edited.txt":          file("edited.txt", 1, 10),
			"src/keep.go":         file("src/keep.go", 1, 10),
			"hidden/x.txt":        file("hidden/x.txt", 1, 10),
			"node_modules/a.js":   file("node_modules/a.js", 1, 10),
			"node_modules/b.js":   file("node_modules/b.js", 1, 10),
			"build/out.bin":       file("build/out.bin", 1, 10),
			"inner/.git":          {Kind: 'g', Name: "inner/.git"},
			"src/notes.txt.cache": file("src/notes.txt.cache", 1, 10),
		},
		Listing: []Entry{
			file("same.txt", 1, 10),
			file("edited.txt", 1, 11),
			{Kind: 'd', Mode: 0o755, Name: "now-dir"},
			file("now-dir/inside.txt", 1, 12),
			{Kind: 'd', Mode: 0o755, Name: "src"},
			file("src/keep.go", 1, 10),
			{Kind: 'p', Name: "pipe"},
			file("hidden/x.txt", 2, 12),
			file("node_modules/a.js", 1, 10),
			file("node_modules/b.js", 2, 13),
			file("new.txt", 3, 14),
			file(".env.local", 3, 14),
			{Kind: 's', Name: "sock"},
			{Kind: 'g', Name: "inner/.git"},
			file("inner/lib.go", 1, 1),
			{Kind: 'g', Name: "src/.git"},
		},
		Hidden:      func(name string) bool { return name == ".env.local" },
		NewlyHidden: func(name string) bool { return name == "hidden/x.txt" },
	}
}

func names(entries []Entry) []string {
	out := []string{}
	for _, e := range entries {
		out = append(out, e.Name)
	}
	return out
}

func TestClassifySortsEveryPath(t *testing.T) {
	plan := Classify(classifyFixture())
	require.Equal(t, 2, plan.Unchanged, "same.txt and src/keep.go match their hints")
	require.Equal(t, []string{"edited.txt"}, names(plan.Pull))
	require.Equal(t, []string{"gone.txt", "now-dir", "pipe"}, plan.DeleteCandidates, "missing, a folder now, or a special file now: all get a second look")
	require.Equal(t, []string{"new.txt", "now-dir/inside.txt"}, names(plan.New))
	require.Equal(t, []string{"node_modules/b.js"}, names(plan.IgnoredChanged), "a copied file git ignored on the host is never new")
	require.Equal(t, []string{"hidden/x.txt"}, plan.KeptByRules)
	require.Equal(t, 1, plan.HiddenNew)
	require.Equal(t, []string{"inner"}, plan.NestedDirs)
	require.Equal(t, 1, plan.NestedEntries)
	require.Equal(t, []string{"src"}, plan.NestedBeside, "a .git beside copied files is dropped alone")
	require.Equal(t, []string{"sock"}, plan.Special)
}

func TestClassifyWithoutHintsReadsEveryCopiedFile(t *testing.T) {
	in := classifyFixture()
	in.Saved = nil
	plan := Classify(in)
	require.Zero(t, plan.Unchanged)
	require.Equal(t, []string{"edited.txt", "same.txt", "src/keep.go"}, names(plan.Pull))
	require.Contains(t, names(plan.New), "node_modules/a.js", "without a listing, copied ignored files go to the ignore check as new")
	require.Empty(t, plan.IgnoredChanged)
	require.Empty(t, plan.KeptByRules, "without hints only a missing file can be named")
}

func TestClassifyNoticesEveryStatField(t *testing.T) {
	base := file("a", 1, 10)
	for name, change := range map[string]func(*Entry){
		"size":  func(e *Entry) { e.Size = 2 },
		"mtime": func(e *Entry) { e.Mtime.Nsec = 1 },
		"ctime": func(e *Entry) { e.Ctime.Nsec = 1 },
		"mode":  func(e *Entry) { e.Mode = 0o755 },
		"kind":  func(e *Entry) { e.Kind = 'l' },
	} {
		t.Run(name, func(t *testing.T) {
			now := base
			change(&now)
			plan := Classify(Input{T0: map[string]TreeEntry{"a": {Mode: ModeFile, ID: "x"}}, Saved: map[string]Entry{"a": base}, Listing: []Entry{now}})
			require.Equal(t, []string{"a"}, names(plan.Pull), "a change in %s alone must make bubble read the file", name)
		})
	}
}

func TestClassifyTreatsAFolderTurnedIntoAFileAsNew(t *testing.T) {
	plan := Classify(Input{
		T0:      map[string]TreeEntry{"x.txt": {Mode: ModeFile, ID: "a"}},
		Saved:   map[string]Entry{"src": {Kind: 'd', Mode: 0o755, Name: "src"}, "x.txt": file("x.txt", 1, 10)},
		Listing: []Entry{{Kind: 'l', Mode: 0o777, Name: "src"}, file("x.txt", 1, 10)},
	})
	require.Equal(t, []string{"src"}, names(plan.New), "a copied folder is not a copied file, so what replaces it is new")
	require.Empty(t, plan.IgnoredChanged)
}

func TestClassifyTakesAFileThatReplacedASpecialFileAsNew(t *testing.T) {
	plan := Classify(Input{
		Saved:   map[string]Entry{"pipe": {Kind: 'p', Name: "pipe"}},
		Listing: []Entry{file("pipe", 1, 10)},
	})
	require.Equal(t, []string{"pipe"}, names(plan.New))
	require.Empty(t, plan.IgnoredChanged)
}

func TestClassifyNoUntrackedListsWhatItLeavesOut(t *testing.T) {
	in := classifyFixture()
	in.NoUntracked = true
	plan := Classify(in)
	require.Empty(t, plan.New)
	require.Equal(t, []string{"new.txt", "now-dir/inside.txt"}, plan.LeftOutUntracked)
}

func TestGitModeFollowsTheOwnerExecBit(t *testing.T) {
	require.Equal(t, ModeExec, Entry{Kind: 'f', Mode: 0o755}.GitMode())
	require.Equal(t, ModeFile, Entry{Kind: 'f', Mode: 0o655}.GitMode())
	require.Equal(t, ModeLink, Entry{Kind: 'l', Mode: 0o777}.GitMode())
}

func TestParentDirsAndGitignoreNames(t *testing.T) {
	dirs := ParentDirs(keysOf(map[string]int{"a/b/c": 1, "a/d": 1, "e": 1}))
	require.Equal(t, map[string]struct{}{"a": {}, "a/b": {}}, dirs)
	require.True(t, IsGitignore(".gitignore"))
	require.True(t, IsGitignore("src/.gitignore"))
	require.False(t, IsGitignore("src/x.gitignore"))
}
