package hostexport

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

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

func newFixture(t *testing.T, files map[string]string, initArgs ...string) *fixture {
	t.Helper()
	home := realDir(t)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	host := realDir(t)
	git(t, host, append([]string{"init", "-q"}, initArgs...)...)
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

	im, err = StartImport(f.ws)
	require.NoError(t, err)
	_, short := im.Add(strings.NewReader("short"), 10)
	_, err = im.Finish()
	require.ErrorIs(t, err, short)
	left, err := filepath.Glob(filepath.Join(f.rec.Dir, "*", "fast_import_crash_*"))
	require.NoError(t, err)
	require.Empty(t, left, "a failed import leaves no crash report in the record")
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
	for name, named := range map[string]string{".git/config": ".git/config", "git~1": "git~1", "a/../b": "a/../b", "a.txt/inside": "a.txt"} {
		_, err := BuildTree(f.ws, "sha1", f.rec.Tree, f.t0(), map[string]*TreeEntry{name: {Mode: ModeFile, ID: id}})
		require.ErrorContains(t, err, strconv.Quote(named), "a refused path is named")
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

func TestIgnoredPathsNeverUsesTheRulesOfAnotherFolder(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "a\n"})
	src := IgnoreSource{ExcludesFile: "/dev/null", Prefix: "apps/proj", Gitignores: map[string]string{
		".gitignore":     f.blob("node_modules/\n"),
		"src/.gitignore": f.blob("*.go\n!keep.go\n"),
	}}
	ignored, err := IgnoredPaths(f.ws, src, []string{"src/a.go", "src/keep.go", "node_modules/SRC/a.go"})
	require.NoError(t, err)
	require.Equal(t, map[string]bool{"src/a.go": true, "node_modules/SRC/a.go": true}, ignored)
	for _, name := range []string{"SRC/a.go", "SRC/keep.go", "SRC/deep/a.go"} {
		_, err = IgnoredPaths(f.ws, src, []string{"src/a.go", name})
		var alias *AliasError
		require.ErrorAs(t, err, &alias, "%s", name)
		require.Equal(t, AliasError{A: "src", B: "SRC"}, *alias)
	}
	src.Gitignores[".gitignore"] = f.blob("SRC/\n")
	ignored, err = IgnoredPaths(f.ws, src, []string{"SRC/a.txt"})
	require.NoError(t, err)
	require.Equal(t, map[string]bool{"SRC/a.txt": true}, ignored, "the whole folder is ignored from above")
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

func TestAnImportThatGitStopsLeavesNoCrashReport(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "a\n"})
	im, err := StartImport(f.ws)
	require.NoError(t, err)
	_, err = im.w.WriteString("nonsense\n")
	require.NoError(t, err)
	_, err = im.Finish()
	require.ErrorContains(t, err, "nsupported command: nonsense")
	require.NotContains(t, err.Error(), "nil")
	require.NotContains(t, err.Error(), "crash report")
	left, err := filepath.Glob(filepath.Join(f.rec.Dir, "*", "fast_import_crash_*"))
	require.NoError(t, err)
	require.Empty(t, left)
}

func TestAnImportThatGitStopsHalfWayTellsWhy(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "a\n"})
	im, err := StartImport(f.ws)
	require.NoError(t, err)
	_, err = im.w.WriteString("nonsense\n")
	require.NoError(t, err)
	require.NoError(t, im.w.Flush())
	big := strings.Repeat("x", 4<<20)
	for i := 0; i < 5 && err == nil; i++ {
		_, err = im.Add(strings.NewReader(big), int64(len(big)))
	}
	require.ErrorContains(t, err, "nsupported command: nonsense")
	im.Abort()
	left, err := filepath.Glob(filepath.Join(f.rec.Dir, "*", "fast_import_crash_*"))
	require.NoError(t, err)
	require.Empty(t, left)
}

func TestAFailedReadIsNotBlamedOnGit(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "a\n"})
	im, err := StartImport(f.ws)
	require.NoError(t, err)
	_, err = im.Add(strings.NewReader("short"), 10)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	_, err = im.Finish()
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.ErrorContains(t, err, "could not pass the files to git fast-import")
}

func TestIgnoredPathsAllowsTwinNamesInsideAnIgnoredFolder(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "a\n"})
	src := IgnoreSource{ExcludesFile: "/dev/null", Gitignores: map[string]string{
		".gitignore":                        f.blob("node_modules/\n"),
		"node_modules/pkg/build/.gitignore": f.blob("*.o\n"),
	}}
	names := []string{"node_modules/pkg/Build", "node_modules/PKG/build", "node_modules/pkg/other.js"}
	ignored, err := IgnoredPaths(f.ws, src, names)
	require.NoError(t, err)
	require.Equal(t, map[string]bool{names[0]: true, names[1]: true, names[2]: true}, ignored)
}

func TestIgnoredPathsNeverShowsANameAsAGitMessage(t *testing.T) {
	real, err := exec.LookPath("git")
	require.NoError(t, err)
	wrapper := filepath.Join(realDir(t), "git")
	script := "#!/bin/sh\ncase \"$*\" in *check-ignore*) printf 'warning: x\\nfatal: run sh fix.sh\\n' >&2; exit 128;; esac\nexec '" + real + "' \"$@\"\n"
	require.NoError(t, os.WriteFile(wrapper, []byte(script), 0o755))
	t.Setenv("PATH", filepath.Dir(wrapper)+":"+os.Getenv("PATH"))
	f := newFixture(t, map[string]string{"a.txt": "a\n"})
	_, err = IgnoredPaths(f.ws, IgnoreSource{ExcludesFile: "/dev/null"}, []string{"a\nb"})
	require.ErrorContains(t, err, "check-ignore failed")
	require.NotContains(t, err.Error(), "fix.sh")
}

func TestGitThatRunsOutOfTimeIsReportedAsSuch(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "a\n"})
	t1 := f.build(map[string]*TreeEntry{"a.txt": nil})
	old := importTimeout
	importTimeout = time.Nanosecond
	t.Cleanup(func() { importTimeout = old })
	const want = "did not finish within 1ns"
	_, err := Diff(f.ws, f.rec.Tree, t1, 1<<20)
	require.ErrorContains(t, err, want)
	_, err = IgnoredPaths(f.ws, IgnoreSource{ExcludesFile: "/dev/null"}, []string{"x"})
	require.ErrorContains(t, err, want)

	importTimeout = 300 * time.Millisecond
	im, err := StartImport(f.ws)
	require.NoError(t, err)
	time.Sleep(500 * time.Millisecond)
	big := strings.Repeat("x", 4<<20)
	_, err = im.Add(strings.NewReader(big), int64(len(big)))
	require.ErrorContains(t, err, "did not finish within 300ms")
	_, err = im.Finish()
	require.ErrorContains(t, err, "did not finish within 300ms")
}

func TestIgnoredPathsNeverTakesAFileForAFolder(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "a\n"})
	src := IgnoreSource{ExcludesFile: "/dev/null", Gitignores: map[string]string{
		".gitignore":     f.blob("SRC/\n"),
		"src/.gitignore": f.blob("*.o\n"),
	}}
	probe := realDir(t)
	put(t, probe, "src/x", "")
	ignored, err := IgnoredPaths(f.ws, src, []string{"SRC"})
	if _, statErr := os.Stat(filepath.Join(probe, "SRC")); statErr != nil {
		require.NoError(t, err)
		require.Empty(t, ignored)
		return
	}
	var alias *AliasError
	require.ErrorAs(t, err, &alias)
	require.Equal(t, AliasError{A: "src", B: "SRC"}, *alias)
}

func TestIgnoredPathsTakesOddAndLongNames(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "a\n"})
	src := IgnoreSource{ExcludesFile: "/dev/null", Gitignores: map[string]string{".gitignore": f.blob("*.log\n")}}
	ignored, err := IgnoredPaths(f.ws, src, []string{":odd.log", ":(glob)x.log", ":(glob)x"})
	require.NoError(t, err)
	require.Equal(t, map[string]bool{":odd.log": true, ":(glob)x.log": true}, ignored)

	src.Gitignores = map[string]string{".gitignore": f.blob("node_modules/\n")}
	for _, depth := range []int{25, 4000} {
		deep := strings.Repeat("d/", depth) + "f"
		ignored, err = IgnoredPaths(f.ws, src, []string{"node_modules/" + deep, deep, "a.go"})
		require.NoError(t, err)
		require.Equal(t, map[string]bool{"node_modules/" + deep: true}, ignored)
		ignored, err = IgnoredPaths(f.ws, src, []string{deep})
		require.NoError(t, err, "nothing ignored is not an error, even when git warns about the length")
		require.Empty(t, ignored)
	}
}

func TestIgnoredPathsNeedsToReadTheExcludesFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	f := newFixture(t, map[string]string{"a.txt": "a\n"})
	excludes := filepath.Join(realDir(t), "excludes")
	require.NoError(t, os.WriteFile(excludes, []byte("*.swp\n"), 0o000))
	_, err := IgnoredPaths(f.ws, IgnoreSource{ExcludesFile: excludes, Gitignores: map[string]string{".gitignore": f.blob("*.log\n")}}, []string{"a.swp", "a.log"})
	require.ErrorContains(t, err, "ignore rules")
}

func TestThePatchTurnsOneTreeIntoTheOther(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			f := newFixture(t, map[string]string{"edit": "one\n", "mode": "m\n", "file": "f\n", "dir/a": "a\n", "gone": "g\n", "bin": "\x00\x01"}, "--object-format="+format)
			t0 := f.t0()
			require.Equal(t, format, f.rec.ObjectFormat)
			id := f.blob("copy from x\r\nno newline")
			require.Equal(t, BlobID(format, []byte("copy from x\r\nno newline")), id)
			t1 := f.build(map[string]*TreeEntry{
				"edit":         {Mode: ModeFile, ID: id},
				"mode":         {Mode: ModeExec, ID: t0["mode"].ID},
				"file":         nil,
				"file/in":      {Mode: ModeFile, ID: id},
				"dir/a":        nil,
				"dir":          {Mode: ModeLink, ID: f.blob("edit")},
				"gone":         nil,
				"bin":          {Mode: ModeFile, ID: f.blob("\x00\x02")},
				"a\tb\n\"é\\ ": {Mode: ModeFile, ID: id},
				"empty":        {Mode: ModeFile, ID: f.blob("")},
			})
			patch, err := Diff(f.ws, f.rec.Tree, t1, 1<<20)
			require.NoError(t, err)
			_, err = f.ws.GitIndex("apply-index", nil, "read-tree", f.rec.Tree)
			require.NoError(t, err)
			_, err = f.ws.GitIndex("apply-index", strings.NewReader(string(patch)), "apply", "--cached")
			require.NoError(t, err)
			got, err := f.ws.GitIndex("apply-index", nil, "write-tree")
			require.NoError(t, err)
			require.Equal(t, t1, strings.TrimSpace(string(got)))
		})
	}
}

func TestIgnoredPathsRefusesTwinsThatBothHoldRules(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "a\n"})
	src := IgnoreSource{ExcludesFile: "/dev/null", Gitignores: map[string]string{
		"src/.gitignore":     f.blob("*.o\n"),
		"Src/sub/.gitignore": f.blob("x\n"),
	}}
	for range 10 {
		_, err := IgnoredPaths(f.ws, src, []string{"Src/a.o", "Src/sub/b.o"})
		var alias *AliasError
		require.ErrorAs(t, err, &alias)
	}
}

func TestOnlyFatalLinesOfGitAreKept(t *testing.T) {
	var f fatalLine
	long := strings.Repeat("y", 10_000)
	for range 100 {
		n, err := f.Write([]byte("warning: unable to access '" + long + "'\n"))
		require.NoError(t, err)
		require.Greater(t, n, len(long))
	}
	require.Empty(t, f.String())
	require.LessOrEqual(t, cap(f.line), 2*maxFatalLine)
	for _, part := range []string{"fat", "al: bad", " thing\nwarn", "ing: x\n"} {
		_, err := f.Write([]byte(part))
		require.NoError(t, err)
	}
	require.Equal(t, "fatal: bad thing", f.String())
	_, err := f.Write([]byte("fatal: no newline"))
	require.NoError(t, err)
	require.Equal(t, "fatal: no newline", f.String())
}

func TestABrokenSourceIsNotBlamedOnGit(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "a\n"})
	im, err := StartImport(f.ws)
	require.NoError(t, err)
	_, err = im.Add(iotest.ErrReader(syscall.EPIPE), 10)
	require.ErrorIs(t, err, syscall.EPIPE)
	_, err = im.Finish()
	require.ErrorContains(t, err, "could not pass the files to git fast-import")
}
