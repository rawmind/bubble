package hostexport

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/copyrecord"
)

func realDir(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	return d
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
	return strings.TrimSpace(string(out))
}

func put(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
}

type fixture struct {
	t    *testing.T
	host string
	rec  *copyrecord.Record
	ws   *copyrecord.Workspace
}

func newFixture(t *testing.T, files map[string]string) *fixture {
	t.Helper()
	home := realDir(t)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	host := realDir(t)
	git(t, host, "init", "-q")
	for name, content := range files {
		put(t, host, name, content)
	}
	git(t, host, "add", "-A")
	git(t, host, "commit", "-q", "-m", "c", "--allow-empty")
	f := &fixture{t: t, host: host}
	f.copy()
	return f
}

func (f *fixture) copy() {
	f.t.Helper()
	dir := filepath.Join(realDir(f.t), "record")
	dest := realDir(f.t)
	push := func() ([]string, error) {
		args := append([]string{"-a", "--delete"}, copyrecord.PushFlags()...)
		out, err := exec.Command("rsync", append(args, f.host+"/", dest+"/")...).CombinedOutput()
		return copyrecord.PushResult(out, err)
	}
	require.NoError(f.t, copyrecord.Run(copyrecord.Job{Source: f.host, Dir: dir, Notices: io.Discard}, push))
	rec, err := copyrecord.Open(dir)
	require.NoError(f.t, err)
	ws, err := rec.Workspace()
	require.NoError(f.t, err)
	f.t.Cleanup(ws.Close)
	f.rec, f.ws = rec, ws
}

func (f *fixture) blob(content string) string {
	f.t.Helper()
	im, err := StartImport(f.ws)
	require.NoError(f.t, err)
	mark, err := im.Add(strings.NewReader(content), int64(len(content)))
	require.NoError(f.t, err)
	ids, err := im.Finish()
	require.NoError(f.t, err)
	return ids[mark]
}

func (f *fixture) t0() map[string]TreeEntry {
	f.t.Helper()
	t0, err := LoadTree(f.ws, f.rec.Tree)
	require.NoError(f.t, err)
	return t0
}

func (f *fixture) build(changes map[string]*TreeEntry) string {
	f.t.Helper()
	t1, err := BuildTree(f.ws, f.rec.ObjectFormat, f.rec.Tree, f.t0(), changes)
	require.NoError(f.t, err)
	return t1
}

func TestImporterGivesGitBlobIDs(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "a\n"})
	require.Equal(t, BlobID("sha1", []byte("hello\n")), f.blob("hello\n"))
	im, err := StartImport(f.ws)
	require.NoError(t, err)
	_, err = im.Add(strings.NewReader("short"), 10)
	require.Error(t, err, "a stream shorter than its declared size is refused")
	im.Abort()
}

func TestLoadTreeListsTheSnapshot(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "a\n", "dir/b.sh": "b\n"})
	t0 := f.t0()
	require.Equal(t, BlobID("sha1", []byte("a\n")), t0["a.txt"].ID)
	require.Equal(t, ModeFile, t0["dir/b.sh"].Mode)
	require.Len(t, t0, 2)
}

func TestBuildTreeStagesExactlyTheChanges(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "a\n", "gone.txt": "g\n"})
	id := f.blob("new\n")
	t1 := f.build(map[string]*TreeEntry{
		"a.txt":     {Mode: ModeExec, ID: id},
		"gone.txt":  nil,
		"add/n.txt": {Mode: ModeFile, ID: id},
		"link":      {Mode: ModeLink, ID: f.blob("a.txt")},
	})
	got, err := LoadTree(f.ws, t1)
	require.NoError(t, err)
	require.Equal(t, map[string]TreeEntry{
		"a.txt":     {Mode: ModeExec, ID: id},
		"add/n.txt": {Mode: ModeFile, ID: id},
		"link":      {Mode: ModeLink, ID: BlobID("sha1", []byte("a.txt"))},
	}, got)
	require.Equal(t, f.rec.Tree, f.build(map[string]*TreeEntry{}), "no change gives the snapshot back")
}

func TestBuildTreeRefusesAPathGitWouldDrop(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "a\n"})
	id := f.blob("x")
	for _, name := range []string{".git/config", "a/../b", "a.txt/inside"} {
		_, err := BuildTree(f.ws, "sha1", f.rec.Tree, f.t0(), map[string]*TreeEntry{name: {Mode: ModeFile, ID: id}})
		require.Error(t, err, "%q must not be staged quietly", name)
	}
}

func TestIgnoredPathsReadsSandboxGitignoresAndHostExcludes(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "a\n"})
	require.NoError(t, os.MkdirAll(filepath.Join(f.host, ".git", "info"), 0o755))
	put(t, f.host, ".git/info/exclude", ".handoff/\n")
	put(t, f.host, ".config/git/ignore", "")
	f.copy()
	excludes := filepath.Join(realDir(t), "excludes")
	require.NoError(t, os.WriteFile(excludes, []byte("*.swp\n"), 0o600))
	gitignores := map[string]string{
		".gitignore":     f.blob("node_modules/\n*.log\n!keep.log\n"),
		"pkg/.gitignore": f.blob("dist\n"),
	}
	candidates := []string{"node_modules/x/y.js", "debug.log", "keep.log", "pkg/dist/a.js", "dist/a.js", ".handoff/TASK.md", "notes.swp", "src/new.go"}
	ignored, err := IgnoredPaths(f.ws, IgnoreSource{ExcludesFile: excludes, Gitignores: gitignores}, candidates)
	require.NoError(t, err)
	require.Equal(t, map[string]bool{
		"node_modules/x/y.js": true, "debug.log": true, "pkg/dist/a.js": true, ".handoff/TASK.md": true, "notes.swp": true,
	}, ignored)

	selfIgnored, err := IgnoredPaths(f.ws, IgnoreSource{ExcludesFile: excludes, Gitignores: map[string]string{
		".gitignore":                f.blob("node_modules/\n"),
		"node_modules/p/.gitignore": f.blob("x\n"),
		"cache/.gitignore":          f.blob("*\n"),
		"src/.gitignore":            f.blob("*.tmp\n"),
	}}, []string{"node_modules/p/.gitignore", "cache/.gitignore", "src/.gitignore", "src/a.tmp", "src/a.go"})
	require.NoError(t, err)
	require.Equal(t, map[string]bool{"node_modules/p/.gitignore": true, "cache/.gitignore": true, "src/a.tmp": true}, selfIgnored,
		"a new .gitignore is itself checked: inside an ignored folder, or ignoring itself, it stays out")

	none, err := IgnoredPaths(f.ws, IgnoreSource{ExcludesFile: excludes}, []string{"src/new.go"})
	require.NoError(t, err)
	require.Empty(t, none, "git exits 1 when nothing is ignored, which is not an error")
}

func TestDiffIsBinarySafeWithoutRenamesAndRepeatable(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "one\ntwo\nthree\n", "bin": "\x00\x01"})
	t1 := f.build(map[string]*TreeEntry{
		"a.txt":   nil,
		"b.txt":   {Mode: ModeFile, ID: f.t0()["a.txt"].ID},
		"bin":     {Mode: ModeFile, ID: f.blob("\x00\x02")},
		"new.txt": {Mode: ModeFile, ID: f.blob("hi\n")},
	})
	patch, err := Diff(f.ws, f.rec.Tree, t1, 1<<20)
	require.NoError(t, err)
	text := string(patch)
	require.NotContains(t, text, "rename from")
	require.Contains(t, text, "deleted file mode 100644")
	require.Contains(t, text, "GIT binary patch")
	again, err := Diff(f.ws, f.rec.Tree, t1, 1<<20)
	require.NoError(t, err)
	require.Equal(t, patch, again, "the same trees give the same bytes")
	_, err = Diff(f.ws, f.rec.Tree, t1, 10)
	require.ErrorContains(t, err, "larger than")
	stat, err := DiffStat(f.ws, f.rec.Tree, t1, "--shortstat")
	require.NoError(t, err)
	require.Contains(t, stat, "4 files changed")
	changes, err := NameStatus(f.ws, f.rec.Tree, t1)
	require.NoError(t, err)
	require.ElementsMatch(t, []Change{{'D', "a.txt"}, {'A', "b.txt"}, {'M', "bin"}, {'A', "new.txt"}}, changes)
	none, err := NameStatus(f.ws, f.rec.Tree, f.rec.Tree)
	require.NoError(t, err)
	require.Empty(t, none)
}

func TestDiffIgnoresHostAttributesAndDrivers(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "one\n", ".gitattributes": "*.txt diff=evil -text\n"})
	put(t, os.Getenv("HOME"), ".gitconfig", "[diff \"evil\"]\n\tcommand = touch "+filepath.Join(f.host, "PWNED")+"\n\ttextconv = touch "+filepath.Join(f.host, "PWNED")+"\n")
	t1 := f.build(map[string]*TreeEntry{"a.txt": {Mode: ModeFile, ID: f.blob("two\n")}})
	patch, err := Diff(f.ws, f.rec.Tree, t1, 1<<20)
	require.NoError(t, err)
	require.Contains(t, string(patch), "+two")
	require.NoFileExists(t, filepath.Join(f.host, "PWNED"))
}

func TestRefuseCopiesAndRenames(t *testing.T) {
	require.Error(t, RefuseCopiesAndRenames([]byte("diff --git a/x b/y\ncopy from x\n")))
	require.Error(t, RefuseCopiesAndRenames([]byte("rename from x\n")))
	require.NoError(t, RefuseCopiesAndRenames([]byte("+copy from x\n")))
}

func TestCheckHostRefusesWhatWouldTouchUncopiedHostFiles(t *testing.T) {
	f := newFixture(t, map[string]string{"src/a.go": "a\n", "keep.txt": "k\n"})
	put(t, f.host, ".env", "SECRET=1\n")
	put(t, f.host, "secret/key", "k\n")
	require.NoError(t, os.Symlink("/etc", filepath.Join(f.host, "linkdir")))
	t0 := f.t0()
	dirs := map[string]struct{}{"src": {}}
	cases := map[string]Change{
		"a new file where a hidden one exists":       {'A', ".env"},
		"a new file in another letter case":          {'A', ".ENV"},
		"a new file inside a folder that was hidden": {'A', "secret/new"},
		"a new file through a symlink":               {'A', "linkdir/x"},
		"a path through a file":                      {'A', "keep.txt/x"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := os.Lstat(filepath.Join(f.host, ".ENV")); err != nil && c.Name == ".ENV" {
				t.Skip("needs a case-insensitive file system")
			}
			var hc *HostCheckError
			err := CheckHost(f.host, dirs, t0, []Change{c})
			require.ErrorAs(t, err, &hc)
		})
	}
	require.NoError(t, CheckHost(f.host, dirs, t0, []Change{{'A', "src/new.go"}, {'A', "brand/new/dir.txt"}, {'M', "src/a.go"}, {'D', "keep.txt"}}))
	require.ErrorContains(t, CheckHost(f.host, dirs, t0, []Change{{'M', "never-copied"}}), "never copied in")
	long := strings.Repeat("d/", 600) + "f"
	require.ErrorContains(t, CheckHost(f.host, dirs, t0, []Change{{'A', long}}), "longer than")
}

func TestDeletionGuardNamesWhatGitCannotRestore(t *testing.T) {
	f := newFixture(t, map[string]string{"clean.txt": "c\n", "edited.txt": "e\n", "staged.txt": "s\n", "exec.sh": "x\n"})
	put(t, f.host, "untracked.txt", "u\n")
	put(t, f.host, "edited.txt", "changed\n")
	put(t, f.host, "staged.txt", "new\n")
	git(t, f.host, "add", "staged.txt")
	put(t, f.host, "staged.txt", "s\n")
	require.NoError(t, os.Chmod(filepath.Join(f.host, "exec.sh"), 0o755))
	got, err := DeletionGuard(f.host, "sha1", true, []string{"clean.txt", "edited.txt", "staged.txt", "untracked.txt", "exec.sh", "already-gone.txt"})
	require.NoError(t, err)
	require.Equal(t, []Unrecoverable{
		{Name: "edited.txt", State: StateUncommitted},
		{Name: "exec.sh", State: StateUncommitted},
		{Name: "staged.txt", State: StateUncommitted},
		{Name: "untracked.txt", State: StateUntracked},
	}, got)
	none, err := DeletionGuard(f.host, "sha1", false, []string{"clean.txt"})
	require.NoError(t, err)
	require.Equal(t, []Unrecoverable{{Name: "clean.txt", State: StateNoRepo}}, none)
}

func TestDeletionGuardInARepoWithoutCommits(t *testing.T) {
	host := realDir(t)
	git(t, host, "init", "-q")
	put(t, host, "a", "1")
	got, err := DeletionGuard(host, "sha1", true, []string{"a"})
	require.NoError(t, err)
	require.Equal(t, []Unrecoverable{{Name: "a", State: StateUntracked}}, got)
}

func TestHostStateTellsOldFromNew(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "old\n"})
	before := f.t0()["a.txt"]
	after := TreeEntry{Mode: ModeFile, ID: BlobID("sha1", []byte("new\n"))}
	require.Equal(t, "old", HostState(f.host, "sha1", "a.txt", &before, &after))
	put(t, f.host, "a.txt", "new\n")
	require.Equal(t, "new", HostState(f.host, "sha1", "a.txt", &before, &after))
	put(t, f.host, "a.txt", "other\n")
	require.Equal(t, "other", HostState(f.host, "sha1", "a.txt", &before, &after))
	require.Equal(t, "new", HostState(f.host, "sha1", "gone", &before, nil))
	require.Equal(t, "old", HostState(f.host, "sha1", "added", nil, &after))
}

func TestIgnoredPathsReadsGitignoresAboveTheProjectFolder(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "a\n"})
	src := IgnoreSource{
		ExcludesFile: "/dev/null",
		Prefix:       "apps/proj",
		Above: map[string][]byte{
			"":     []byte("*.log\n/apps/proj/out/\n/top-only\n"),
			"apps": []byte("scratch/\n/proj/gen\n"),
		},
		Gitignores: map[string]string{".gitignore": f.blob("!keep.log\n/local\n")},
	}
	candidates := []string{"debug.log", "keep.log", "out/x", "src/out/x", "top-only", "scratch/s", "gen", "src/gen", "local", ":odd.log", "plain.txt"}
	ignored, err := IgnoredPaths(f.ws, src, candidates)
	require.NoError(t, err)
	require.Equal(t, map[string]bool{"debug.log": true, "out/x": true, "scratch/s": true, "gen": true, "local": true, ":odd.log": true}, ignored)

	for _, bad := range []IgnoreSource{
		{ExcludesFile: "/dev/null", Prefix: "../escape"},
		{ExcludesFile: "/dev/null", Prefix: "/abs"},
		{ExcludesFile: "/dev/null", Prefix: "apps/proj", Above: map[string][]byte{"other": nil}},
		{ExcludesFile: "/dev/null", Prefix: "apps/proj", Above: map[string][]byte{"apps/proj": nil}},
		{ExcludesFile: "/dev/null", Above: map[string][]byte{"": nil}},
	} {
		_, err := IgnoredPaths(f.ws, bad, []string{"x"})
		require.Error(t, err, "%+v", bad)
	}
}

func TestIgnoredPathsNamesGitignoresItCannotLayOut(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "a\n"})
	_, err := IgnoredPaths(f.ws, IgnoreSource{ExcludesFile: "/dev/null", Gitignores: map[string]string{
		"src/.gitignore": f.blob("a\n"),
		"SRC/.gitignore": f.blob("b\n"),
	}}, []string{"x"})
	var alias *AliasError
	require.ErrorAs(t, err, &alias)
	require.ErrorContains(t, err, `"SRC/.gitignore" and "src/.gitignore"`)

	deep := strings.Repeat(strings.Repeat("d", 200)+"/", 25) + ".gitignore"
	_, err = IgnoredPaths(f.ws, IgnoreSource{ExcludesFile: "/dev/null", Gitignores: map[string]string{deep: f.blob("a\n")}}, []string{"x"})
	var layout *IgnoreLayoutError
	require.ErrorAs(t, err, &layout)
	require.ErrorContains(t, err, "path too long")
	require.ErrorContains(t, err, "Nothing was written")
	require.NotContains(t, err.Error(), f.ws.Path(""), "no temp path of the record leaks into the message")
}

func TestIgnoredPathsReadsManyGitignoresInOneGitCall(t *testing.T) {
	real, err := exec.LookPath("git")
	require.NoError(t, err)
	counter := filepath.Join(realDir(t), "calls")
	wrapper := filepath.Join(realDir(t), "git")
	script := "#!/bin/sh\ncase \"$*\" in *cat-file*) echo x >> '" + counter + "';; esac\nexec '" + real + "' \"$@\"\n"
	require.NoError(t, os.WriteFile(wrapper, []byte(script), 0o755))
	t.Setenv("PATH", filepath.Dir(wrapper)+":"+os.Getenv("PATH"))
	f := newFixture(t, map[string]string{"a.txt": "a\n"})
	many := map[string]string{}
	var candidates []string
	want := map[string]bool{}
	for i := 0; i < 300; i++ {
		dir := "d" + strconv.Itoa(i)
		many[dir+"/.gitignore"] = f.blob("skip" + strconv.Itoa(i%7) + "\n")
		candidates = append(candidates, dir+"/skip"+strconv.Itoa(i%7), dir+"/skip"+strconv.Itoa(i%7+1))
		want[dir+"/skip"+strconv.Itoa(i%7)] = true
	}
	require.NoError(t, os.WriteFile(counter, nil, 0o600))
	ignored, err := IgnoredPaths(f.ws, IgnoreSource{ExcludesFile: "/dev/null", Gitignores: many}, candidates)
	require.NoError(t, err)
	require.Equal(t, want, ignored)
	calls, err := os.ReadFile(counter)
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(string(calls), "x"), "every .gitignore is read by one git cat-file")
}

func TestHostCheckTakesAnAddedFileTheHostAlreadyHoldsAsLanded(t *testing.T) {
	f := newFixture(t, map[string]string{"src/a.go": "package a\n"})
	put(t, f.host, "docs/new.md", "# new\n")
	put(t, f.host, "src/extra.go", "package extra\n")
	entry := func(content string) TreeEntry {
		return TreeEntry{Mode: ModeFile, ID: BlobID(f.rec.ObjectFormat, []byte(content))}
	}
	check := HostCheck{
		RepoDir:    f.host,
		Format:     f.rec.ObjectFormat,
		CopiedDirs: map[string]struct{}{"src": {}},
		T0:         f.t0(),
		T1:         map[string]TreeEntry{"docs/new.md": entry("# new\n"), "src/extra.go": entry("package extra\n"), "docs/other.md": entry("o\n")},
	}
	add := func(name string) []Change { return []Change{{Status: 'A', Name: name}} }
	require.NoError(t, check.Check(add("docs/new.md")), "the folder came with the file")
	require.NoError(t, check.Check(add("src/extra.go")))
	require.Error(t, check.Check(add("docs/other.md")), "a file the host lacks still cannot go into a folder that was not copied")

	check.T1["src/extra.go"] = entry("package different\n")
	err := check.Check(add("src/extra.go"))
	require.ErrorContains(t, err, "bubble run --sync")
	require.ErrorContains(t, err, "bubble reset")
	check.T1["src/extra.go"] = TreeEntry{Mode: ModeExec, ID: BlobID(f.rec.ObjectFormat, []byte("package extra\n"))}
	require.Error(t, check.Check(add("src/extra.go")), "the mode counts")

	check.T1["src/extra.go"] = entry("package extra\n")
	check.Hidden = func(name string) bool { return name == "src/extra.go" }
	require.Error(t, check.Check(add("src/extra.go")), "a path the rules hide is never compared with the host file")
	check.Hidden = nil

	check.T1["src/EXTRA.go"] = entry("package extra\n")
	if _, err := os.Lstat(filepath.Join(f.host, "src/EXTRA.go")); err == nil {
		require.Error(t, check.Check(add("src/EXTRA.go")), "another spelling of a host file is not that file")
	}

	require.NoError(t, os.Remove(filepath.Join(f.host, "docs/new.md")))
	require.NoError(t, os.Remove(filepath.Join(f.host, "docs")))
	outside := realDir(t)
	put(t, outside, "new.md", "# new\n")
	require.NoError(t, os.Symlink(outside, filepath.Join(f.host, "docs")))
	require.ErrorContains(t, check.Check(add("docs/new.md")), "not a folder", "a symlinked folder is refused before any file in it is read")
}

func TestHostCheckTakesAPathThePatchTurnsBetweenFileAndFolder(t *testing.T) {
	f := newFixture(t, map[string]string{"README.md": "r\n", "src/a.go": "a\n", "src/b/c.go": "c\n", "keep.txt": "k\n"})
	check := HostCheck{
		RepoDir:    f.host,
		Format:     f.rec.ObjectFormat,
		CopiedDirs: map[string]struct{}{"src": {}, "src/b": {}},
		T0:         f.t0(),
	}
	require.NoError(t, check.Check([]Change{{'D', "README.md"}, {'A', "README.md/x.txt"}}), "a file the patch deletes may become a folder")
	require.Error(t, check.Check([]Change{{'A', "keep.txt/x"}}), "a file the patch keeps is still in the way")

	put(t, f.host, "README.md", "changed on the host\n")
	require.ErrorContains(t, check.Check([]Change{{'D', "README.md"}, {'A', "README.md/x.txt"}}), "not a folder", "a host file that is not the copied one is not replaced")

	whole := []Change{{'D', "src/a.go"}, {'D', "src/b/c.go"}, {'A', "src"}}
	require.NoError(t, check.Check(whole), "a folder the patch empties may become a file")
	require.ErrorContains(t, check.Check([]Change{{'D', "src/a.go"}, {'A', "src"}}), `"src/b/c.go"`, "a folder the patch leaves files in is still in the way")

	put(t, f.host, "src/b/untracked.go", "u\n")
	require.ErrorContains(t, check.Check(whole), `"src/b/untracked.go"`, "a host file that was never copied is never deleted")
	require.NoError(t, os.Remove(filepath.Join(f.host, "src/b/untracked.go")))

	require.NoError(t, os.Symlink("/etc", filepath.Join(f.host, "src/b/link")))
	require.ErrorContains(t, check.Check(whole), `"src/b/link"`, "a symlink inside is not followed and still counts")
	require.NoError(t, os.Remove(filepath.Join(f.host, "src/b/link")))

	put(t, f.host, "other/x", "x\n")
	require.Error(t, check.Check([]Change{{'A', "other"}}), "a folder that was not copied is never replaced")
}
