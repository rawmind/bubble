package vm

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/text/unicode/norm"

	"bubble/internal/config"
)

func isolateHostGit(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	require.NoError(t, os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[user]\n\tname = t\n\temail = t@example.invalid\n[init]\n\tdefaultBranch = main\n"), 0o644))
	return home
}

func realDir(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	return d
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
	return strings.TrimSpace(string(out))
}

func writeTestFile(t *testing.T, dir, name, content string, mode os.FileMode) {
	t.Helper()
	p := filepath.Join(dir, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(content), mode))
	require.NoError(t, os.Chmod(p, mode))
}

func newHostRepo(t *testing.T) string {
	t.Helper()
	isolateHostGit(t)
	dir := realDir(t)
	gitIn(t, dir, "init", "-q")
	return dir
}

type recordHarness struct {
	t       *testing.T
	cfg     config.Config
	source  string
	dest    string
	notices *bytes.Buffer
	hints   func(dest string) ([]listEntry, error)
	pushes  int
	onPush  func(n int)
	after   func(n int)
}

func newRecordHarness(t *testing.T, source string) *recordHarness {
	t.Helper()
	h := &recordHarness{t: t, cfg: config.Config{Name: "proj", SandboxDir: realDir(t)}, source: source, dest: realDir(t), notices: &bytes.Buffer{}}
	origNotice, origHints := workspaceNoticeWriter, listCopyForHints
	t.Cleanup(func() { workspaceNoticeWriter, listCopyForHints = origNotice, origHints })
	workspaceNoticeWriter = h.notices
	h.hints = func(string) ([]listEntry, error) { return nil, nil }
	listCopyForHints = func(_ workspaceLock, _ string, _ config.Config, dest string) ([]listEntry, error) {
		return h.hints(dest)
	}
	return h
}

func (h *recordHarness) copy(key string) error {
	h.t.Helper()
	matcher, err := readBubbleIgnore(h.source)
	require.NoError(h.t, err)
	push := func() ([]string, error) {
		h.pushes++
		if h.onPush != nil {
			h.onPush(h.pushes)
		}
		args := append([]string{"-a", "--delete", "--delete-excluded", "--ignore-times", "--out-format=" + sentPrefix + "%n"}, matcher.toRsyncArgs()...)
		out, err := exec.Command("rsync", append(args, h.source+"/", h.dest+"/")...).CombinedOutput()
		if err != nil && !onlyVanishedFiles(out, err) {
			return nil, fmt.Errorf("push: %v: %s", err, out)
		}
		sent := sentNames(out)
		if h.after != nil {
			h.after(h.pushes)
		}
		return sent, nil
	}
	return runRecordedCopy(copyJob{vmName: "vm", cfg: h.cfg, lock: testLock(), source: h.source, dest: h.dest, key: key, matcher: matcher}, push)
}

func (h *recordHarness) dir(key string) string { return copyRecordDir(h.cfg, key) }

func (h *recordHarness) meta(key string) copyRecordMeta {
	h.t.Helper()
	m, err := readCopyRecordMeta(h.dir(key))
	require.NoError(h.t, err)
	return m
}

func (h *recordHarness) storeGit(key string, args ...string) string {
	h.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Env = append(os.Environ(), "GIT_DIR="+filepath.Join(h.dir(key), copyRecordStoreDir))
	out, err := cmd.CombinedOutput()
	require.NoError(h.t, err, "git %v: %s", args, out)
	return string(out)
}

func (h *recordHarness) tree(key string) map[string]string {
	h.t.Helper()
	m := h.meta(key)
	out := h.storeGit(key, "ls-tree", "-r", "-z", m.Tree)
	got := map[string]string{}
	for _, rec := range strings.Split(out, "\x00") {
		if rec == "" {
			continue
		}
		meta, name, _ := strings.Cut(rec, "\t")
		f := strings.Fields(meta)
		got[name] = f[0] + " " + h.storeGit(key, "cat-file", "blob", f[2])
	}
	return got
}

func (h *recordHarness) visible(key string) []string {
	h.t.Helper()
	m := h.meta(key)
	data, err := readZlibFile(filepath.Join(h.dir(key), fmt.Sprintf("visible.%d.z", m.Generation)))
	require.NoError(h.t, err)
	var out []string
	for _, rec := range strings.Split(string(data), "\x00") {
		if rec != "" {
			out = append(out, rec)
		}
	}
	return out
}

func (h *recordHarness) names(key, kind string) []string {
	h.t.Helper()
	m := h.meta(key)
	data, err := readZlibFile(filepath.Join(h.dir(key), fmt.Sprintf("%s.%d.z", kind, m.Generation)))
	require.NoError(h.t, err)
	var out []string
	for _, rec := range strings.Split(string(data), "\x00") {
		if rec != "" {
			out = append(out, rec)
		}
	}
	return out
}

func TestCopyRecordKey(t *testing.T) {
	require.Equal(t, "main", copyRecordKey(""))
	require.Equal(t, "repo-api", copyRecordKey("api"))
	require.Equal(t, "repo-org+api", copyRecordKey("org/api"))
	cfg := config.Config{SandboxDir: "/sb"}
	require.Equal(t, "/sb/base/repo-api", copyRecordDir(cfg, "repo-api"))
}

func TestUnescapeRsyncName(t *testing.T) {
	for in, want := range map[string]string{
		"plain":            "plain",
		`nl\#012name`:      "nl\nname",
		`lit\#134#141`:     `lit\#141`,
		`back\slash`:       `back\slash`,
		`short\#01`:        `short\#01`,
		`notoct\#089`:      `notoct\#089`,
		"caf\xc3\xa9":      "caf\xc3\xa9",
		`mixed\#302\#240x`: "mixed\xc2\xa0x",
		`end\#`:            `end\#`,
	} {
		require.Equal(t, want, unescapeRsyncName(in), "%q", in)
	}
}

func TestProbeCopyListsWhatRsyncCopies(t *testing.T) {
	isolateHostGit(t)
	dir := realDir(t)
	writeTestFile(t, dir, "a.txt", "a", 0o644)
	writeTestFile(t, dir, "run.sh", "#!/bin/sh\n", 0o755)
	writeTestFile(t, dir, "sub/b.txt", "bb", 0o644)
	writeTestFile(t, dir, "nl\nname", "x", 0o644)
	writeTestFile(t, dir, `back\slash`, "x", 0o644)
	writeTestFile(t, dir, "tab\tname", "x", 0o644)
	writeTestFile(t, dir, ".git/config", "x", 0o644)
	writeTestFile(t, dir, "skip/me", "x", 0o644)
	writeTestFile(t, dir, "logs/keep.log", "x", 0o644)
	writeTestFile(t, dir, "logs/drop.log", "x", 0o644)
	writeTestFile(t, dir, ".bubbleignore", "skip/\nlogs/*.log\n!logs/keep.log\n", 0o644)
	require.NoError(t, os.Symlink("a.txt", filepath.Join(dir, "link")))
	require.NoError(t, syscall.Mkfifo(filepath.Join(dir, "fifo"), 0o644))
	matcher, err := readBubbleIgnore(dir)
	require.NoError(t, err)

	res, err := probeCopy(dir, t.TempDir(), matcher)
	require.NoError(t, err)
	byName := map[string]visibleEntry{}
	var order []string
	for _, e := range res.visible {
		byName[e.name] = e
		order = append(order, e.name)
	}
	require.IsIncreasing(t, order)
	for _, gone := range []string{".git", ".git/config", "skip", "skip/me", "logs/drop.log"} {
		require.NotContains(t, byName, gone)
	}
	require.Equal(t, visibleEntry{kind: 'f', size: 1, mtime: byName["a.txt"].mtime, name: "a.txt"}, byName["a.txt"])
	require.True(t, byName["run.sh"].exec)
	require.Equal(t, byte('d'), byName["sub"].kind)
	require.Equal(t, int64(0), byName["sub"].size)
	require.Equal(t, byte('l'), byName["link"].kind)
	require.Equal(t, int64(len("a.txt")), byName["link"].size)
	require.Equal(t, byte('o'), byName["fifo"].kind)
	for _, n := range []string{"nl\nname", `back\slash`, "tab\tname", "logs/keep.log", "sub/b.txt", ".bubbleignore"} {
		require.Contains(t, byName, n)
	}
}

func TestProbeCopyRefusesWhatRsyncMustNotList(t *testing.T) {
	orig := runRsyncList
	t.Cleanup(func() { runRsyncList = orig })
	dir := realDir(t)
	for out, want := range map[string]string{"/etc/passwd\n": "absolute path", "a/../b\n": "empty, . or .. part", "a//b\n": "empty, . or .. part", "x/./y\n": "empty, . or .. part"} {
		runRsyncList = func(...string) ([]byte, []byte, error) { return []byte(out), nil, nil }
		_, err := probeCopy(dir, t.TempDir(), IgnoreMatcher{})
		require.ErrorContains(t, err, want, "%q", out)
	}
	runRsyncList = func(...string) ([]byte, []byte, error) { return []byte("gone\n"), nil, nil }
	res, err := probeCopy(dir, t.TempDir(), IgnoreMatcher{})
	require.NoError(t, err, "a file that vanished after rsync listed it is a change, not a failure")
	require.Equal(t, []string{"gone"}, res.vanished)
	require.Empty(t, res.visible)

	writeTestFile(t, dir, "a", "x", 0o644)
	runRsyncList = func(...string) ([]byte, []byte, error) { return []byte("./\na\na\n./a\n"), nil, nil }
	res, err = probeCopy(dir, t.TempDir(), IgnoreMatcher{})
	require.NoError(t, err)
	require.Len(t, res.visible, 1, "repeated names count once")

	runRsyncList = func(...string) ([]byte, []byte, error) {
		return nil, []byte("rsync: first\nrsync: link_stat failed\n"), errors.New("exit status 23")
	}
	_, err = probeCopy(dir, t.TempDir(), IgnoreMatcher{})
	require.ErrorContains(t, err, "link_stat failed")
	runRsyncList = func(...string) ([]byte, []byte, error) { return nil, nil, errors.New("exit status 1") }
	_, err = probeCopy(dir, t.TempDir(), IgnoreMatcher{})
	require.ErrorContains(t, err, "exit status 1")
}

func TestListHostFilesOutsideGit(t *testing.T) {
	isolateHostGit(t)
	h, err := listHostFiles(realDir(t))
	require.NoError(t, err)
	require.False(t, h.git)
	require.Equal(t, "sha1", h.objectFormat)
	require.True(t, h.lists("anything"), "outside git every copied file is a snapshot path")
}

func TestListHostFilesInGit(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, ".gitignore", "build/\n", 0o644)
	writeTestFile(t, dir, "tracked.txt", "t", 0o644)
	writeTestFile(t, dir, "build/out.o", "o", 0o644)
	writeTestFile(t, dir, "local.txt", "l", 0o644)
	writeTestFile(t, dir, "secret.env", "s", 0o644)
	writeTestFile(t, dir, ".git/info/exclude", "secret.env\n", 0o644)
	writeTestFile(t, dir, "global.tmp", "g", 0o644)
	writeTestFile(t, filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "git"), "ignore", "*.tmp\n", 0o644)
	gitIn(t, dir, "add", "tracked.txt", ".gitignore")
	gitIn(t, dir, "commit", "-qm", "c")

	h, err := listHostFiles(dir)
	require.NoError(t, err)
	require.True(t, h.git)
	require.Equal(t, "sha1", h.objectFormat)
	require.Equal(t, gitIn(t, dir, "rev-parse", "HEAD"), h.commit)
	require.True(t, h.lists("tracked.txt"))
	require.True(t, h.lists("local.txt"), "untracked files that git does not ignore are listed")
	require.False(t, h.lists("build/out.o"))
	require.False(t, h.lists("secret.env"), "info/exclude is respected")
	require.False(t, h.lists("global.tmp"), "the global excludes file is respected")

	sub := filepath.Join(dir, "sub")
	writeTestFile(t, sub, "inner.txt", "i", 0o644)
	h, err = listHostFiles(sub)
	require.NoError(t, err)
	require.True(t, h.lists("inner.txt"), "a project inside a repo lists its own relative paths")
	require.False(t, h.lists("tracked.txt"))
}

func TestListHostFilesWithoutCommitsAndInSHA256(t *testing.T) {
	isolateHostGit(t)
	dir := realDir(t)
	gitIn(t, dir, "init", "-q", "--object-format=sha256")
	h, err := listHostFiles(dir)
	require.NoError(t, err)
	require.Equal(t, "sha256", h.objectFormat)
	require.Empty(t, h.commit)
}

func TestListHostFilesFindsGitlinks(t *testing.T) {
	dir := newHostRepo(t)
	inner := filepath.Join(dir, "vendor", "lib")
	require.NoError(t, os.MkdirAll(inner, 0o755))
	gitIn(t, inner, "init", "-q")
	writeTestFile(t, inner, "f", "x", 0o644)
	gitIn(t, inner, "add", "f")
	gitIn(t, inner, "commit", "-qm", "c")
	gitIn(t, dir, "add", "vendor/lib")
	h, err := listHostFiles(dir)
	require.NoError(t, err)
	require.Equal(t, []string{"vendor/lib"}, h.gitlinks)
}

func TestNestedRepos(t *testing.T) {
	visible := []visibleEntry{
		{kind: 'd', name: "a"},
		{kind: 'd', name: "a/.git"},
		{kind: 'f', name: "a/.git/HEAD"},
		{kind: 'd', name: "b"},
		{kind: 'd', name: "caf\u00e9"},
		{kind: 'f', name: "x/.git"},
	}
	require.Equal(t, []string{"a", "b", "caf\u00e9", "gone", "x"}, nestedRepos(visible, []string{"b", norm.NFD.String("caf\u00e9"), "gone"}))
	require.Empty(t, nestedRepos([]visibleEntry{{kind: 'd', name: ".git"}}, nil))
}

func TestSnapshotPaths(t *testing.T) {
	visible := []visibleEntry{
		{kind: 'f', name: "keep"},
		{kind: 'l', name: "link"},
		{kind: 'd', name: "dir"},
		{kind: 'o', name: "fifo"},
		{kind: 'f', name: "ignored"},
		{kind: 'f', name: "nested/file"},
		{kind: 'f', name: "deep/.git/config"},
		{kind: 'f', name: norm.NFD.String("caf\u00e9")},
	}
	host := hostFiles{git: true, files: map[string]struct{}{}, nfc: map[string]struct{}{}}
	for _, n := range []string{"keep", "link", "dir", "fifo", "nested/file", "deep/.git/config", "caf\u00e9"} {
		host.files[n] = struct{}{}
		host.nfc[norm.NFC.String(n)] = struct{}{}
	}
	var got []string
	for _, e := range snapshotPaths(visible, host, []string{"nested"}) {
		got = append(got, e.name)
	}
	require.Equal(t, []string{"keep", "link", norm.NFD.String("caf\u00e9")}, got, "only files and links git lists, outside nested repos, joined on NFC and kept in the probe's bytes")
}

func TestRecordedCopyBuildsTheSnapshot(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, ".gitignore", "node_modules/\n", 0o644)
	writeTestFile(t, dir, "a.txt", "alpha\r\n", 0o644)
	writeTestFile(t, dir, "run.sh", "#!/bin/sh\n", 0o755)
	writeTestFile(t, dir, "node_modules/pkg/index.js", "x", 0o644)
	writeTestFile(t, dir, "untracked.txt", "u", 0o644)
	writeTestFile(t, dir, norm.NFD.String("caf\u00e9.txt"), "c", 0o644)
	require.NoError(t, os.Symlink("a.txt", filepath.Join(dir, "link")))
	writeTestFile(t, dir, ".gitattributes", "*.txt text eol=crlf filter=evil\n", 0o644)
	marker := filepath.Join(realDir(t), "ran")
	gitIn(t, dir, "config", "filter.evil.clean", "touch "+marker+"; cat")
	gitIn(t, dir, "config", "core.hooksPath", realDir(t))
	nested := filepath.Join(dir, "inner")
	require.NoError(t, os.MkdirAll(nested, 0o755))
	gitIn(t, nested, "init", "-q")
	writeTestFile(t, nested, "in.txt", "i", 0o644)
	gitIn(t, dir, "add", "a.txt", "run.sh", ".gitignore")
	gitIn(t, dir, "commit", "-qm", "c")
	_ = os.Remove(marker)
	h := newRecordHarness(t, dir)

	require.NoError(t, h.copy("main"))
	tree := h.tree("main")
	require.Equal(t, "100644 alpha\r\n", tree["a.txt"], "raw bytes, no filter or line-ending rule")
	require.Equal(t, "100755 #!/bin/sh\n", tree["run.sh"])
	require.Equal(t, "120000 a.txt", tree["link"])
	require.Equal(t, "100644 u", tree["untracked.txt"])
	require.Equal(t, "100644 c", tree[norm.NFD.String("caf\u00e9.txt")], "an NFD name joins git's NFC listing and keeps the probe's bytes")
	require.NotContains(t, tree, "node_modules/pkg/index.js", "ignored files are copied but not in the snapshot")
	require.NotContains(t, tree, "inner/in.txt", "files of a nested repo are not in the snapshot")
	require.NoFileExists(t, marker, "no filter from the host repo runs while the snapshot is built")
	require.Contains(t, h.names("main", "nested"), "inner")
	require.FileExists(t, filepath.Join(h.dest, "node_modules/pkg/index.js"))

	require.Contains(t, strings.Join(h.visible("main"), "\n"), " node_modules/pkg/index.js")
	require.NotContains(t, strings.Join(h.visible("main"), "\n"), " .git/")
}

func TestRecordedCopyMetaAndGenerations(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, "a", "1", 0o644)
	writeTestFile(t, dir, ".bubbleignore", "# c\nz/\n!z/keep\ny/\n", 0o644)
	writeTestFile(t, dir, ".git/info/exclude", "local-only\n", 0o644)
	writeTestFile(t, filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "git"), "ignore", "*.swp\n", 0o644)
	gitIn(t, dir, "add", "a")
	gitIn(t, dir, "commit", "-qm", "c")
	h := newRecordHarness(t, dir)
	origNow := copyRecordNow
	t.Cleanup(func() { copyRecordNow = origNow })
	copyRecordNow = func() time.Time { return time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC) }

	require.NoError(t, h.copy("main"))
	m := h.meta("main")
	require.Equal(t, copyRecordVersion, m.Version)
	require.Equal(t, 1, m.Generation)
	require.True(t, m.Git)
	require.Equal(t, "sha1", m.ObjectFormat)
	require.Equal(t, gitIn(t, dir, "rev-parse", "HEAD"), m.HostCommit)
	require.Equal(t, []string{"z/", "!z/keep", "y/"}, m.BubbleIgnore, "rules are kept in file order")
	require.Equal(t, "2026-12-23T10:00:00Z", m.Time)
	require.True(t, isHexID(m.Tree))
	excludes, err := os.ReadFile(filepath.Join(h.dir("main"), "excludes"))
	require.NoError(t, err)
	require.Equal(t, "*.swp\n", string(excludes))
	info, err := os.ReadFile(filepath.Join(h.dir("main"), copyRecordStoreDir, "info", "exclude"))
	require.NoError(t, err)
	require.Equal(t, "local-only\n", string(info))
	st, err := os.Stat(filepath.Join(h.dir("main"), copyRecordFile))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), st.Mode().Perm())
	st, err = os.Stat(h.dir("main"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), st.Mode().Perm())
	refs := h.storeGit("main", "for-each-ref")
	require.Empty(t, refs, "the store has no refs")
	require.NoDirExists(t, filepath.Join(h.dir("main"), copyRecordStoreDir, "hooks"))

	writeTestFile(t, dir, "a", "22", 0o644)
	require.NoError(t, h.copy("main"))
	m2 := h.meta("main")
	require.Equal(t, 2, m2.Generation)
	require.NotEqual(t, m.Tree, m2.Tree)
	for _, kind := range []string{"visible", "nested", "ctime"} {
		require.NoFileExists(t, filepath.Join(h.dir("main"), kind+".1.z"), "old generations are removed")
		require.FileExists(t, filepath.Join(h.dir("main"), kind+".2.z"))
	}
	leftovers, _ := filepath.Glob(filepath.Join(h.dir("main"), ".*.tmp-*"))
	require.Empty(t, leftovers)
}

func TestRecordedCopyOutsideGit(t *testing.T) {
	isolateHostGit(t)
	dir := realDir(t)
	writeTestFile(t, dir, "a", "1", 0o644)
	writeTestFile(t, dir, "node_modules/x", "2", 0o644)
	h := newRecordHarness(t, dir)
	require.NoError(t, h.copy("main"))
	m := h.meta("main")
	require.False(t, m.Git)
	require.Empty(t, m.HostCommit)
	tree := h.tree("main")
	require.Equal(t, "100644 1", tree["a"])
	require.Equal(t, "100644 2", tree["node_modules/x"])
}

func TestRecordedCopyOfAnEmptyRepo(t *testing.T) {
	dir := newHostRepo(t)
	h := newRecordHarness(t, dir)
	require.NoError(t, h.copy("main"))
	require.Empty(t, h.tree("main"))
}

func TestRecordedCopyRemovesTheRecordBeforeThePush(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, "a", "1", 0o644)
	h := newRecordHarness(t, dir)
	require.NoError(t, h.copy("main"))
	recordFile := filepath.Join(h.dir("main"), copyRecordFile)
	sawRecord := true
	h.onPush = func(int) { _, err := os.Stat(recordFile); sawRecord = err == nil }
	require.NoError(t, h.copy("main"))
	require.False(t, sawRecord, "no record exists while the push runs")

	matcher, _ := readBubbleIgnore(dir)
	err := runRecordedCopy(copyJob{vmName: "vm", cfg: h.cfg, lock: testLock(), source: dir, dest: h.dest, key: "main", matcher: matcher}, func() ([]string, error) { return nil, errors.New("push failed") })
	require.ErrorContains(t, err, "push failed")
	require.NoFileExists(t, recordFile, "a failed push leaves no record")
}

func TestRecordedCopyCopiesAgainWhenAFileChanges(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, "a", "1", 0o644)
	h := newRecordHarness(t, dir)
	h.onPush = func(n int) {
		if n == 1 {
			writeTestFile(t, dir, "a", "changed", 0o644)
		}
	}
	require.NoError(t, h.copy("main"))
	require.Equal(t, 2, h.pushes)
	require.Contains(t, h.notices.String(), "changed on the host during the copy; copying again")
	require.Equal(t, "100644 changed", h.tree("main")["a"])
}

func TestRecordedCopyRefusesWhenFilesKeepChanging(t *testing.T) {
	dir := newHostRepo(t)
	for i := 0; i < 7; i++ {
		writeTestFile(t, dir, fmt.Sprintf("f%d", i), "x", 0o644)
	}
	h := newRecordHarness(t, dir)
	h.onPush = func(n int) {
		for i := 0; i < 7; i++ {
			writeTestFile(t, dir, fmt.Sprintf("f%d", i), strings.Repeat("y", n+1), 0o644)
		}
	}
	err := h.copy("main")
	var changed *copyChangedError
	require.ErrorAs(t, err, &changed)
	require.Equal(t, 2, h.pushes)
	require.Contains(t, err.Error(), "f0")
	require.Contains(t, err.Error(), "and 2 more")
	require.NoFileExists(t, filepath.Join(h.dir("main"), copyRecordFile))
}

func TestRecordedCopyNoticesAFileRemovedDuringTheCopy(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, "a", "1", 0o644)
	writeTestFile(t, dir, "b", "2", 0o644)
	h := newRecordHarness(t, dir)
	h.onPush = func(n int) {
		if n == 1 {
			require.NoError(t, os.Remove(filepath.Join(dir, "b")))
		}
	}
	require.NoError(t, h.copy("main"))
	require.Equal(t, 2, h.pushes)
	require.NotContains(t, h.tree("main"), "b")
}

func TestRecordedCopyStoresCtimeHintsForCopiedPathsOnly(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, "a", "1", 0o644)
	h := newRecordHarness(t, dir)
	h.hints = func(dest string) ([]listEntry, error) {
		require.Equal(t, h.dest, dest)
		return []listEntry{
			{kind: 'f', name: "a", ctime: fileTime{sec: 1700000000, nsec: 5}},
			{kind: 'f', name: "made-in-vm", ctime: fileTime{sec: 1}},
		}, nil
	}
	require.NoError(t, h.copy("main"))
	require.Equal(t, []string{"1700000000.000000005 a"}, h.names("main", "ctime"))
}

func TestRecordedCopyWithoutHintsStillWritesTheRecord(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, "a", "1", 0o644)
	h := newRecordHarness(t, dir)
	h.hints = func(string) ([]listEntry, error) { return nil, errors.New("jail broke") }
	require.NoError(t, h.copy("main"))
	require.Contains(t, h.notices.String(), "could not read the change times of the copy (jail broke)")
	require.Empty(t, h.names("main", "ctime"))
	require.True(t, isHexID(h.meta("main").Tree))
}

func TestRecordedCopyReplacesAStoreOfAnotherFormat(t *testing.T) {
	isolateHostGit(t)
	dir := realDir(t)
	gitIn(t, dir, "init", "-q")
	writeTestFile(t, dir, "a", "1", 0o644)
	h := newRecordHarness(t, dir)
	require.NoError(t, h.copy("main"))
	require.Len(t, h.meta("main").Tree, 40)

	require.NoError(t, os.RemoveAll(filepath.Join(dir, ".git")))
	gitIn(t, dir, "init", "-q", "--object-format=sha256")
	require.NoError(t, h.copy("main"))
	require.Equal(t, "sha256", h.meta("main").ObjectFormat)
	require.Len(t, h.meta("main").Tree, 64)
	require.Equal(t, "100644 1", h.tree("main")["a"])
}

func TestRecordedCopyReplacesWhateverStandsAtTheStore(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, "a", "1", 0o644)
	h := newRecordHarness(t, dir)
	require.NoError(t, os.MkdirAll(h.dir("main"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(h.dir("main"), copyRecordStoreDir), nil, 0o600))
	require.NoError(t, h.copy("main"))
	info, err := os.Lstat(filepath.Join(h.dir("main"), copyRecordStoreDir))
	require.NoError(t, err)
	require.True(t, info.IsDir())
	require.Equal(t, "100644 1", h.tree("main")["a"])
}

func TestRecordedCopyKeepsReposApart(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, "a", "1", 0o644)
	h := newRecordHarness(t, dir)
	require.NoError(t, h.copy("main"))
	require.NoError(t, h.copy(copyRecordKey("api")))
	require.FileExists(t, filepath.Join(h.cfg.SandboxDir, "base", "main", copyRecordFile))
	require.FileExists(t, filepath.Join(h.cfg.SandboxDir, "base", "repo-api", copyRecordFile))
}

func TestWriteBlobFlagsAFileThatChangedSinceTheProbe(t *testing.T) {
	dir := realDir(t)
	writeTestFile(t, dir, "f", "1234", 0o644)
	probe, err := statVisible(dir, "f")
	require.NoError(t, err)
	check := func(e visibleEntry) bool {
		var b bytes.Buffer
		w := bufio.NewWriter(&b)
		ok, err := writeBlob(w, 1, dir, e)
		require.NoError(t, err)
		require.NoError(t, w.Flush())
		require.True(t, strings.HasPrefix(b.String(), "blob\nmark :1\ndata "), "the stream stays valid: %q", b.String())
		return ok
	}
	require.True(t, check(probe))

	writeTestFile(t, dir, "f", "12", 0o644)
	require.NoError(t, os.Chtimes(filepath.Join(dir, "f"), time.Unix(probe.mtime, 0), time.Unix(probe.mtime, 0)))
	require.False(t, check(probe), "a shorter file")

	grown := probe
	grown.size = 1
	writeTestFile(t, dir, "f", "1", 0o644)
	require.NoError(t, os.Chtimes(filepath.Join(dir, "f"), time.Unix(probe.mtime, 0), time.Unix(probe.mtime, 0)))
	require.True(t, check(grown))

	require.NoError(t, os.Remove(filepath.Join(dir, "f")))
	require.False(t, check(probe), "a removed file")
	require.NoError(t, syscall.Mkfifo(filepath.Join(dir, "f"), 0o644))
	require.False(t, check(probe), "a FIFO in its place is not opened for reading")
	require.NoError(t, os.Remove(filepath.Join(dir, "f")))
	require.NoError(t, os.Symlink("1234", filepath.Join(dir, "f")))
	require.False(t, check(probe), "a symlink in its place is not followed")

	link := visibleEntry{kind: 'l', size: 4, name: "f"}
	require.True(t, check(link))
	link.size = 3
	require.False(t, check(link), "a link whose target changed")
	link.name = "missing"
	require.False(t, check(link))
}

func TestWriteBlobFlagsAFileThatGrewWhileRead(t *testing.T) {
	dir := realDir(t)
	writeTestFile(t, dir, "f", "1234", 0o644)
	probe, err := statVisible(dir, "f")
	require.NoError(t, err)
	probe.size = 3
	var b bytes.Buffer
	w := bufio.NewWriter(&b)
	ok, err := writeBlob(w, 1, dir, probe)
	require.NoError(t, err)
	require.False(t, ok, "size differs from the probe")
}

func TestCheckStagedExactly(t *testing.T) {
	id := strings.Repeat("a", 40)
	files := []snapshotFile{{entry: visibleEntry{kind: 'f', name: "a"}, blob: id}, {entry: visibleEntry{kind: 'l', name: "l"}, blob: id}}
	ok := "100644 " + id + " 0\ta\x00120000 " + id + " 0\tl\x00"
	require.NoError(t, checkStagedExactly([]byte(ok), files))
	require.ErrorContains(t, checkStagedExactly([]byte("100644 "+id+" 0\ta\x00"), files), "1 files instead of 2")
	require.ErrorContains(t, checkStagedExactly([]byte(ok+"100644 "+id+" 0\textra\x00"), files), "extra")
	require.ErrorContains(t, checkStagedExactly([]byte("100755 "+id+" 0\ta\x00120000 "+id+" 0\tl\x00"), files), "did not mean")
}

func TestReadMarks(t *testing.T) {
	dir := realDir(t)
	p := filepath.Join(dir, "marks")
	id := strings.Repeat("b", 40)
	require.NoError(t, os.WriteFile(p, []byte(":1 "+id+"\n:2 "+id+"\njunk\n:x y\n"), 0o600))
	ids, err := readMarks(p, 2)
	require.NoError(t, err)
	require.Equal(t, id, ids[2])
	_, err = readMarks(p, 3)
	require.ErrorContains(t, err, "file 3")
	_, err = readMarks(filepath.Join(dir, "none"), 0)
	require.NoError(t, err)
	_, err = readMarks(filepath.Join(dir, "none"), 1)
	require.Error(t, err)
}

func TestIsHexID(t *testing.T) {
	require.True(t, isHexID(strings.Repeat("0", 40)))
	require.True(t, isHexID(strings.Repeat("f", 64)))
	for _, s := range []string{"", strings.Repeat("0", 39), strings.Repeat("A", 40), strings.Repeat("g", 40)} {
		require.False(t, isHexID(s), s)
	}
}

func TestSnapshotMode(t *testing.T) {
	require.Equal(t, "100644", snapshotMode(visibleEntry{kind: 'f'}))
	require.Equal(t, "100755", snapshotMode(visibleEntry{kind: 'f', exec: true}))
	require.Equal(t, "120000", snapshotMode(visibleEntry{kind: 'l', exec: true}))
}

func TestMergeNames(t *testing.T) {
	require.Equal(t, []string{"a", "b", "c"}, mergeNames([]string{"c", "a"}, []string{"a", "b"}))
	require.Empty(t, mergeNames(nil, nil))
}

func TestCopyChangedErrorNamesUpToFive(t *testing.T) {
	require.Equal(t, `bubble: error: files on the host changed while bubble copied them, twice in a row: "a". Stop whatever is writing them and run the command again`, (&copyChangedError{names: []string{"a"}}).Error())
	msg := (&copyChangedError{names: []string{"1", "2", "3", "4", "5", "6"}}).Error()
	require.Contains(t, msg, `"1", "2", "3", "4", "5" and 1 more`)
	require.Contains(t, (&copyChangedError{names: []string{"a\nb", "\x1b[31m"}}).Error(), `"a\nb", "\x1b[31m"`, "names are quoted for the terminal")
}

func TestEncodeRecordFiles(t *testing.T) {
	v := []visibleEntry{{kind: 'f', exec: true, size: 3, mtime: 9, name: "a b"}, {kind: 'd', name: "d"}}
	require.Equal(t, "f 1 3 9 a b\x00d 0 0 0 d\x00", string(encodeVisible(v)))
	require.Equal(t, "x\x00y\x00", string(encodeNames([]string{"x", "y"})))
	z := zlibBytes([]byte("hello"))
	p := filepath.Join(realDir(t), "z")
	require.NoError(t, os.WriteFile(p, z, 0o600))
	got, err := readZlibFile(p)
	require.NoError(t, err)
	require.Equal(t, "hello", string(got))
}

func TestReadCopyRecordMeta(t *testing.T) {
	dir := realDir(t)
	_, err := readCopyRecordMeta(dir)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.NoError(t, os.WriteFile(filepath.Join(dir, copyRecordFile), []byte("{"), 0o600))
	_, err = readCopyRecordMeta(dir)
	require.Error(t, err)
	data, _ := json.Marshal(copyRecordMeta{Version: 99})
	require.NoError(t, os.WriteFile(filepath.Join(dir, copyRecordFile), data, 0o600))
	_, err = readCopyRecordMeta(dir)
	require.ErrorContains(t, err, "version 99")
	require.NoError(t, removeCopyRecordMeta(dir))
	require.NoError(t, removeCopyRecordMeta(dir), "removing a missing record is fine")
}

func TestHostGlobalExcludesFollowsCoreExcludesFile(t *testing.T) {
	dir := newHostRepo(t)
	custom := filepath.Join(realDir(t), "my-ignore")
	require.NoError(t, os.WriteFile(custom, []byte("custom\n"), 0o644))
	gitIn(t, dir, "config", "--global", "core.excludesFile", custom)
	got, err := hostGlobalExcludes(dir)
	require.NoError(t, err)
	require.Equal(t, "custom\n", string(got))
	gitIn(t, dir, "config", "--global", "--unset", "core.excludesFile")
	got, err = hostGlobalExcludes(dir)
	require.NoError(t, err)
	require.Empty(t, got, "no global excludes file means an empty copy")
}

func TestSyncDirHandsTheJobToTheRecordedCopy(t *testing.T) {
	t.Setenv("HOME", realDir(t))
	cfg := syncWorkspaceTestConfig(t)
	origRec, origExec, origPush := recordedCopy, runShellExec, runRsyncPush
	t.Cleanup(func() { recordedCopy, runShellExec, runRsyncPush = origRec, origExec, origPush })
	runShellExec = func(string, ...string) ([]byte, error) { return nil, nil }
	pushed := 0
	runRsyncPush = func(...string) ([]byte, error) { pushed++; return nil, nil }
	writeTestFile(t, filepath.Join(os.Getenv("HOME"), ".lima", "vm"), "ssh.config", "Host x\n", 0o644)
	src := realDir(t)
	writeTestFile(t, src, ".bubbleignore", "skip/\n", 0o644)
	var got copyJob
	recordedCopy = func(job copyJob, push func() ([]string, error)) error {
		got = job
		_, err := push()
		return err
	}
	lock := testLock()
	require.NoError(t, syncDir(lock, "vm", cfg, src, "/dest", copyRecordKey("api")))
	require.Equal(t, "repo-api", got.key)
	require.Equal(t, src, got.source)
	require.Equal(t, "/dest", got.dest)
	require.Equal(t, lock, got.lock)
	require.Equal(t, []string{"skip/"}, got.matcher.rulesInOrder())
	require.Equal(t, 1, pushed)
}

func TestWriteFileAtomic(t *testing.T) {
	dir := realDir(t)
	p := filepath.Join(dir, "f")
	require.NoError(t, writeFileAtomic(p, []byte("one")))
	require.NoError(t, writeFileAtomic(p, []byte("two")))
	data, err := os.ReadFile(p)
	require.NoError(t, err)
	require.Equal(t, "two", string(data))
	entries, _ := os.ReadDir(dir)
	require.Len(t, entries, 1)
	require.Error(t, writeFileAtomic(filepath.Join(dir, "missing", "f"), nil))
}

func TestRecordedCopyCopiesAgainWhenTheSnapshotSawAChange(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, "a", "1", 0o644)
	h := newRecordHarness(t, dir)
	orig := snapshotStep
	t.Cleanup(func() { snapshotStep = orig })
	calls := 0
	snapshotStep = func(store *snapshotStore, host hostFiles, source string, visible []visibleEntry) snapshotResult {
		calls++
		res := orig(store, host, source, visible)
		if calls == 1 {
			res.changed = []string{"a"}
		}
		return res
	}
	require.NoError(t, h.copy("main"))
	require.Equal(t, 2, h.pushes, "a change only the snapshot saw still makes bubble copy again")
	require.Contains(t, h.notices.String(), "copying again")
}

func TestBuildSnapshotReportsAStaleProbe(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, "a", "12345", 0o644)
	e, err := statVisible(dir, "a")
	require.NoError(t, err)
	e.size = 2
	store, err := prepareSnapshotStore(filepath.Join(realDir(t), "rec"), "sha1")
	require.NoError(t, err)
	defer store.close()
	host, err := listHostFiles(dir)
	require.NoError(t, err)
	host.git = false
	res := buildSnapshot(store, host, dir, []visibleEntry{e})
	require.NoError(t, res.err)
	require.Equal(t, []string{"a"}, res.changed)
	require.Empty(t, res.tree, "no tree is written from a stale read")
}

func TestMergeNamesSortsTheResult(t *testing.T) {
	require.Equal(t, []string{"a", "b", "z"}, mergeNames([]string{"z"}, []string{"b", "a"}))
}

func blobCheck(t *testing.T, dir string, e visibleEntry) bool {
	t.Helper()
	var b bytes.Buffer
	w := bufio.NewWriter(&b)
	ok, err := writeBlob(w, 1, dir, e)
	require.NoError(t, err)
	require.NoError(t, w.Flush())
	return ok
}

func TestWriteBlobNoticesEachKindOfChangeAlone(t *testing.T) {
	dir := realDir(t)
	writeTestFile(t, dir, "f", "1234", 0o644)
	probe, err := statVisible(dir, "f")
	require.NoError(t, err)
	when := time.Unix(probe.mtime, 0)

	writeTestFile(t, dir, "f", "5678", 0o644)
	require.NoError(t, os.Chtimes(filepath.Join(dir, "f"), when.Add(time.Hour), when.Add(time.Hour)))
	require.False(t, blobCheck(t, dir, probe), "same size, different mtime")

	writeTestFile(t, dir, "target", "abcd", 0o644)
	require.NoError(t, os.Chtimes(filepath.Join(dir, "target"), when, when))
	require.NoError(t, os.Remove(filepath.Join(dir, "f")))
	require.NoError(t, os.Symlink("target", filepath.Join(dir, "f")))
	require.False(t, blobCheck(t, dir, probe), "a symlink to a file of the same size and mtime is not followed")

	require.NoError(t, os.Remove(filepath.Join(dir, "f")))
	writeTestFile(t, dir, "empty", "", 0o644)
	empty, err := statVisible(dir, "empty")
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(dir, "empty")))
	require.NoError(t, syscall.Mkfifo(filepath.Join(dir, "empty"), 0o644))
	require.NoError(t, os.Chtimes(filepath.Join(dir, "empty"), time.Unix(empty.mtime, 0), time.Unix(empty.mtime, 0)))
	require.False(t, blobCheck(t, dir, empty), "a FIFO with the same size and mtime is not a regular file")
}

func TestCopyBlobData(t *testing.T) {
	run := func(data string, size int64) (bool, string) {
		var b bytes.Buffer
		w := bufio.NewWriter(&b)
		ok, err := copyBlobData(w, strings.NewReader(data), size)
		require.NoError(t, err)
		require.NoError(t, w.Flush())
		return ok, b.String()
	}
	ok, out := run("abc", 3)
	require.True(t, ok)
	require.Equal(t, "abc\n", out)
	ok, out = run("ab", 3)
	require.False(t, ok, "a short read is a change")
	require.Equal(t, "ab\x00\n", out, "padded so the fast-import stream stays valid")
	ok, out = run("abcd", 3)
	require.False(t, ok, "a longer file is a change")
	require.Equal(t, "abc\n", out)
}

func TestWriteTreeRefusesAnIndexThatDiffersFromThePlan(t *testing.T) {
	isolateHostGit(t)
	store, err := prepareSnapshotStore(filepath.Join(realDir(t), "rec"), "sha1")
	require.NoError(t, err)
	defer store.close()
	src := realDir(t)
	writeTestFile(t, src, "a", "1", 0o644)
	e, err := statVisible(src, "a")
	require.NoError(t, err)
	files, changed, err := store.importBlobs(src, []visibleEntry{e, e})
	require.NoError(t, err)
	require.Empty(t, changed)
	_, err = store.writeTree(files)
	require.ErrorContains(t, err, "staged 1 files instead of 2")
	files[1].blob = strings.Repeat("0", 40)
	_, err = store.writeTree(files[:1])
	require.NoError(t, err)
}

func TestRecordedCopyNoticesASameSizeEditInTheSameSecond(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, "a", "1111", 0o644)
	before, err := os.Lstat(filepath.Join(dir, "a"))
	require.NoError(t, err)
	h := newRecordHarness(t, dir)
	h.onPush = func(n int) {
		if n == 1 {
			writeTestFile(t, dir, "a", "2222", 0o644)
			require.NoError(t, os.Chtimes(filepath.Join(dir, "a"), before.ModTime(), before.ModTime()))
		}
	}
	require.NoError(t, h.copy("main"))
	require.Equal(t, 2, h.pushes, "a rewrite that keeps size and mtime still changes ctime")
	require.Equal(t, "100644 2222", h.tree("main")["a"])
}

func TestRecordedCopyNoticesNewFilesUnlessGitIgnoresTheirFolder(t *testing.T) {
	for _, tc := range []struct {
		name   string
		create string
		pushes int
	}{
		{"a new top-level file", "new.txt", 2},
		{"a new file in a folder", "sub/new.txt", 2},
		{"a new file in an ignored folder", "node_modules/new.js", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := newHostRepo(t)
			writeTestFile(t, dir, ".gitignore", "node_modules/\n", 0o644)
			writeTestFile(t, dir, "sub/a", "1", 0o644)
			writeTestFile(t, dir, "node_modules/x.js", "1", 0o644)
			h := newRecordHarness(t, dir)
			h.onPush = func(n int) {
				if n == 1 {
					writeTestFile(t, dir, tc.create, "n", 0o644)
				}
			}
			require.NoError(t, h.copy("main"))
			require.Equal(t, tc.pushes, h.pushes)
			h.requireRecordMatchesCopy("main")
		})
	}
}

func TestRecordedCopyToleratesChurnInIgnoredFiles(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, ".gitignore", "logs/\n", 0o644)
	writeTestFile(t, dir, "a", "1", 0o644)
	writeTestFile(t, dir, "logs/app.log", "x", 0o644)
	h := newRecordHarness(t, dir)
	h.onPush = func(n int) {
		writeTestFile(t, dir, "logs/app.log", strings.Repeat("x", n+5), 0o644)
	}
	require.NoError(t, h.copy("main"))
	require.Equal(t, 1, h.pushes, "changes git ignores do not make bubble copy again")
}

func TestRecordedCopyFailsOnABrokenRepoInsteadOfCopyingEverything(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, ".gitignore", "secret\n", 0o644)
	writeTestFile(t, dir, "secret", "s", 0o644)
	writeTestFile(t, dir, "a", "1", 0o644)
	h := newRecordHarness(t, dir)
	require.NoError(t, h.copy("main"))
	require.FileExists(t, filepath.Join(h.dir("main"), copyRecordFile))
	writeTestFile(t, dir, ".git/config", "[broken\n", 0o644)
	err := h.copy("main")
	require.ErrorContains(t, err, "could not tell whether")
	require.Equal(t, 1, h.pushes, "the copy is not touched when git cannot read the repo")
	require.FileExists(t, filepath.Join(h.dir("main"), copyRecordFile), "the old record stays when nothing was copied")
}

func TestListHostFilesIgnoresGitVariablesOfTheCaller(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, "mine", "1", 0o644)
	other := newHostRepo(t)
	writeTestFile(t, other, "theirs", "1", 0o644)
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	t.Setenv("GIT_WORK_TREE", other)
	h, err := listHostFiles(dir)
	require.NoError(t, err)
	require.True(t, h.git)
	require.True(t, h.lists("mine"))
	_, listed := h.files["theirs"]
	require.False(t, listed)
}

func TestListHostFilesRefusesABareRepoAndAGitFolder(t *testing.T) {
	isolateHostGit(t)
	bare := realDir(t)
	gitIn(t, bare, "init", "-q", "--bare")
	_, err := listHostFiles(bare)
	require.ErrorContains(t, err, "could not tell whether", "a folder shaped like a bare repo is not read as one")

	dir := newHostRepo(t)
	_, err = listHostFiles(filepath.Join(dir, ".git"))
	require.ErrorContains(t, err, "not a work tree")
}

func TestListHostFilesRunsNoFsmonitorAndKeepsDecomposedNames(t *testing.T) {
	dir := newHostRepo(t)
	marker := filepath.Join(realDir(t), "ran")
	hook := filepath.Join(realDir(t), "hook.sh")
	require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755))
	gitIn(t, dir, "config", "core.fsmonitor", hook)
	gitIn(t, dir, "config", "core.precomposeUnicode", "true")
	nfd := norm.NFD.String("caf\u00e9")
	writeTestFile(t, dir, nfd, "c", 0o644)
	h, err := listHostFiles(dir)
	require.NoError(t, err)
	require.NoFileExists(t, marker, "no fsmonitor program runs")
	_, exact := h.files[nfd]
	require.True(t, exact, "names come back as the bytes on disk")
}

func TestHostGlobalExcludesResolvesARelativePathAgainstTheRepo(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, "my-ignore", "rel\n", 0o644)
	gitIn(t, dir, "config", "core.excludesFile", "my-ignore")
	got, err := hostGlobalExcludes(dir)
	require.NoError(t, err)
	require.Equal(t, "rel\n", string(got))
}

func TestRecordedCopyGenerationKeepsCountingAfterAFailure(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, "a", "1", 0o644)
	h := newRecordHarness(t, dir)
	require.NoError(t, h.copy("main"))
	matcher, _ := readBubbleIgnore(dir)
	err := runRecordedCopy(copyJob{vmName: "vm", cfg: h.cfg, lock: testLock(), source: dir, dest: h.dest, key: "main", matcher: matcher}, func() ([]string, error) { return nil, errors.New("push failed") })
	require.Error(t, err)
	require.NoFileExists(t, filepath.Join(h.dir("main"), copyRecordFile))
	require.NoError(t, h.copy("main"))
	require.Equal(t, 2, h.meta("main").Generation, "a new record never reuses the number of an older one")
}

func TestNextCopyGeneration(t *testing.T) {
	dir := realDir(t)
	require.Equal(t, 1, nextCopyGeneration(dir))
	for _, f := range []string{"visible.4.z", "ctime.7.z", "nested.x.z", "other.9", "visible.3.z.tmp"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, f), nil, 0o600))
	}
	require.Equal(t, 8, nextCopyGeneration(dir))
	data, _ := json.Marshal(copyRecordMeta{Version: copyRecordVersion, Generation: 12})
	require.NoError(t, os.WriteFile(filepath.Join(dir, copyRecordFile), data, 0o600))
	require.Equal(t, 13, nextCopyGeneration(dir))
}

func TestRecordedCopyRecreatesTheStoreSoItDoesNotGrow(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, "a", "1", 0o644)
	h := newRecordHarness(t, dir)
	count := func() string {
		cmd := exec.Command("git", "count-objects", "-v")
		cmd.Env = append(os.Environ(), "GIT_DIR="+filepath.Join(h.dir("main"), copyRecordStoreDir))
		out, err := cmd.CombinedOutput()
		require.NoError(t, err)
		return string(out)
	}
	require.NoError(t, h.copy("main"))
	first := count()
	for i := 0; i < 3; i++ {
		writeTestFile(t, dir, "a", strings.Repeat("x", i+2), 0o644)
		require.NoError(t, h.copy("main"))
	}
	require.Equal(t, first, count())
}

func TestRecordedCopyClearsScratchLeftByAKill(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, "a", "1", 0o644)
	h := newRecordHarness(t, dir)
	writeTestFile(t, filepath.Join(h.dir("main"), "tmp"), "junk", "x", 0o600)
	writeTestFile(t, h.dir("main"), ".record.json.tmp-123", "x", 0o600)
	require.NoError(t, h.copy("main"))
	require.NoDirExists(t, filepath.Join(h.dir("main"), "tmp"))
	require.NoFileExists(t, filepath.Join(h.dir("main"), ".record.json.tmp-123"))
}

func TestRecordedCopyStopsBeforeThePushWhenGitIsMissing(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, "a", "1", 0o644)
	h := newRecordHarness(t, dir)
	require.NoError(t, h.copy("main"))
	t.Setenv("PATH", realDir(t))
	require.Error(t, h.copy("main"))
	require.Equal(t, 1, h.pushes, "the copy is not touched")
	require.FileExists(t, filepath.Join(h.dir("main"), copyRecordFile))
}

func TestPrepareSnapshotStoreRefusesAnUnknownFormat(t *testing.T) {
	_, err := prepareSnapshotStore(realDir(t), "md5")
	require.ErrorContains(t, err, "unknown object format")
}

func TestStampOf(t *testing.T) {
	dir := realDir(t)
	writeTestFile(t, dir, "f", "abc", 0o644)
	when := time.Unix(1700000000, 123456789)
	require.NoError(t, os.Chtimes(filepath.Join(dir, "f"), when, when))
	info, err := os.Lstat(filepath.Join(dir, "f"))
	require.NoError(t, err)
	s := stampOf(info)
	require.Equal(t, int64(3), s.size)
	require.Equal(t, when.UnixNano(), s.mtime)
	require.NotZero(t, s.ctime)
	require.NotZero(t, s.ino)
	require.True(t, s.touchedSince(time.Unix(0, s.ctime)))
	require.False(t, s.touchedSince(time.Unix(0, s.ctime+1)))
	require.True(t, s.touchedSince(time.Unix(0, s.mtime)), "a later mtime counts too")
}

func TestStoreGitRunsWithAFixedEnvironment(t *testing.T) {
	s := &snapshotStore{gitDir: "/rec/git", tmp: "/rec/tmp"}
	env := s.env(true)
	for _, want := range []string{"PATH=" + copyRecordFixedPath, "HOME=/rec/tmp/home", "LC_ALL=C", "GIT_DIR=/rec/git", "GIT_INDEX_FILE=/rec/tmp/index", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ATTR_NOSYSTEM=1", "GIT_NO_REPLACE_OBJECTS=1", "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "GIT_LITERAL_PATHSPECS=1"} {
		require.Contains(t, env, want)
	}
	require.NotContains(t, s.env(false), "GIT_DIR=/rec/git")
	flags := strings.Join(storeGitFlags, " ")
	for _, want := range []string{"--no-pager", "core.hooksPath=/dev/null", "core.fsmonitor=false", "core.attributesFile=/dev/null", "core.ignoreCase=false", "core.precomposeUnicode=false", "core.protectHFS=true", "core.protectNTFS=true"} {
		require.Contains(t, flags, want)
	}
	host := strings.Join(hostRepoGitConfig, " ")
	for _, want := range []string{"core.fsmonitor=false", "core.precomposeUnicode=false", "safe.bareRepository=explicit"} {
		require.Contains(t, host, want)
	}
}

func TestStoreGitIgnoresAHostileHome(t *testing.T) {
	home := isolateHostGit(t)
	marker := filepath.Join(realDir(t), "ran")
	require.NoError(t, os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[core]\n\thooksPath = /nonexistent\n\tfsmonitor = touch "+marker+"\n[alias]\n\twrite-tree = !touch "+marker+"\n"), 0o644))
	dir := newHostRepoKeepingHome(t)
	writeTestFile(t, dir, "a", "1", 0o644)
	h := newRecordHarness(t, dir)
	require.NoError(t, h.copy("main"))
	require.NoFileExists(t, marker)
}

func newHostRepoKeepingHome(t *testing.T) string {
	t.Helper()
	dir := realDir(t)
	cmd := exec.Command("git", "-C", dir, "-c", "core.fsmonitor=false", "init", "-q")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	return dir
}

func TestTheDefaultCopyStepIsTheRecordedCopy(t *testing.T) {
	require.Equal(t, reflect.ValueOf(runRecordedCopy).Pointer(), reflect.ValueOf(defaultRecordedCopy).Pointer())
}

func TestSyncDirWritesARecordThroughTheRealStep(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, "a", "1", 0o644)
	t.Setenv("HOME", realDir(t))
	cfg := syncWorkspaceTestConfig(t)
	dest := realDir(t)
	origRec, origExec, origPush, origHints := recordedCopy, runShellExec, runRsyncPush, listCopyForHints
	t.Cleanup(func() {
		recordedCopy, runShellExec, runRsyncPush, listCopyForHints = origRec, origExec, origPush, origHints
	})
	recordedCopy = runRecordedCopy
	runShellExec = func(string, ...string) ([]byte, error) { return nil, nil }
	listCopyForHints = func(workspaceLock, string, config.Config, string) ([]listEntry, error) { return nil, nil }
	var calls [][]string
	var during, afterCall func(call int)
	runRsyncPush = func(args ...string) ([]byte, error) {
		calls = append(calls, args)
		if during != nil {
			during(len(calls))
		}
		var local []string
		for i := 0; i < len(args); i++ {
			switch {
			case args[i] == "-e":
				i++
			case strings.HasPrefix(args[i], "--rsync-path="):
			case args[i] == "lima-vm:"+dest+"/":
				local = append(local, dest+"/")
			default:
				local = append(local, args[i])
			}
		}
		out, err := exec.Command("rsync", local...).CombinedOutput()
		if afterCall != nil {
			afterCall(len(calls))
		}
		return out, err
	}
	writeTestFile(t, filepath.Join(os.Getenv("HOME"), ".lima", "vm"), "ssh.config", "Host x\n", 0o644)
	require.NoError(t, syncDir(testLock(), "vm", cfg, dir, dest, copyRecordKey("")))
	m, err := readCopyRecordMeta(copyRecordDir(cfg, "main"))
	require.NoError(t, err)
	require.True(t, isHexID(m.Tree))
	require.FileExists(t, filepath.Join(dest, "a"))
	require.Len(t, calls, 1)
	require.Contains(t, calls[0], "--ignore-times", "every push compares every file")

	info, _ := os.Lstat(filepath.Join(dir, "a"))
	writeTestFile(t, dir, "a", "2", 0o644)
	require.NoError(t, os.Chtimes(filepath.Join(dir, "a"), info.ModTime(), info.ModTime()))
	calls = nil
	require.NoError(t, syncDir(testLock(), "vm", cfg, dir, dest, copyRecordKey("")))
	require.Len(t, calls, 1)
	data, err := os.ReadFile(filepath.Join(dest, "a"))
	require.NoError(t, err)
	require.Equal(t, "2", string(data), "a same-size edit that kept its mtime still reaches the copy")

	calls = nil
	during = func(call int) {
		if call == 1 {
			writeTestFile(t, dir, "ghost", "boo", 0o644)
		}
	}
	afterCall = func(call int) {
		if call == 1 {
			require.NoError(t, os.Remove(filepath.Join(dir, "ghost")))
		}
	}
	require.NoError(t, syncDir(testLock(), "vm", cfg, dir, dest, copyRecordKey("")))
	require.GreaterOrEqual(t, len(calls), 2, "syncDir reports what rsync sent, so a file the probe never saw makes bubble copy again")
	require.NoFileExists(t, filepath.Join(dest, "ghost"))

	calls, during, afterCall = nil, nil, nil
	real := runRsyncPush
	runRsyncPush = func(args ...string) ([]byte, error) {
		out, err := real(args...)
		require.NoError(t, err, string(out))
		failed := exec.Command("sh", "-c", "exit 23").Run()
		return append(out, []byte("rsync(1): error: node_modules/x: open (2) in /p: No such file or directory\n")...), failed
	}
	require.NoError(t, syncDir(testLock(), "vm", cfg, dir, dest, copyRecordKey("")), "a file that vanished during the push does not fail it")
	runRsyncPush = func(args ...string) ([]byte, error) {
		failed := exec.Command("sh", "-c", "exit 23").Run()
		return []byte("rsync(1): error: a: Permission denied\n"), failed
	}
	require.ErrorContains(t, syncDir(testLock(), "vm", cfg, dir, dest, copyRecordKey("")), "Failed to sync project into sandbox")
}

func TestPostCopyCheck(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, ".gitignore", "ign/\n", 0o644)
	writeTestFile(t, dir, "t0", "1", 0o644)
	writeTestFile(t, dir, "ign/x", "1", 0o644)
	host, err := listHostFiles(dir)
	require.NoError(t, err)
	fresh := func() (probeResult, snapshotResult) {
		p, err := probeCopy(dir, t.TempDir(), IgnoreMatcher{})
		require.NoError(t, err)
		snap := snapshotResult{}
		for _, e := range snapshotPaths(p.visible, host, nil) {
			snap.files = append(snap.files, snapshotFile{entry: e})
		}
		return p, snap
	}
	check := func(p probeResult, snap snapshotResult, coarse bool) []string {
		after, err := listHostFiles(dir)
		require.NoError(t, err)
		return mergeNames(nil, postCopyCheck(dir, host, after, snap, p, time.Now().Add(time.Hour), coarse))
	}

	p, snap := fresh()
	require.Empty(t, check(p, snap, false))

	p, snap = fresh()
	info, _ := os.Lstat(filepath.Join(dir, "t0"))
	writeTestFile(t, dir, "t0", "2", 0o644)
	require.NoError(t, os.Chtimes(filepath.Join(dir, "t0"), info.ModTime(), info.ModTime()))
	require.Equal(t, []string{"t0"}, check(p, snap, false), "a snapshot file whose stamp changed")

	p, snap = fresh()
	writeTestFile(t, dir, "ign/y", "1", 0o644)
	writeTestFile(t, dir, "ign/x", "22", 0o644)
	require.Empty(t, check(p, snap, false), "ignored files do not count")

	p, snap = fresh()
	writeTestFile(t, dir, "new", "1", 0o644)
	require.Equal(t, []string{"new"}, check(p, snap, false), "a file git now lists")
	require.NoError(t, os.Remove(filepath.Join(dir, "new")))

	p, snap = fresh()
	p.vanished = []string{"t0", "ign/gone"}
	require.Equal(t, []string{"t0"}, check(p, snap, false), "a vanished file counts only if git listed it")

	p, snap = fresh()
	require.Empty(t, check(p, snap, false))
	after, _ := listHostFiles(dir)
	require.Equal(t, []string{".gitignore", "t0"}, mergeNames(nil, postCopyCheck(dir, host, after, snap, p, time.Unix(0, 0), true)), "on a coarse file system anything touched near the start counts")
	require.Empty(t, postCopyCheck(dir, host, after, snap, p, time.Unix(0, 0), false), "on APFS the start time is not used")
}

func TestListingDifference(t *testing.T) {
	a := hostFiles{git: true, files: map[string]struct{}{"x": {}, "y": {}}}
	b := hostFiles{git: true, files: map[string]struct{}{"y": {}, "z": {}}}
	require.Equal(t, []string{"x", "z"}, mergeNames(nil, listingDifference(a, b)))
	require.Empty(t, listingDifference(a, a))
	require.Equal(t, []string{"."}, listingDifference(a, hostFiles{}))
	c := a
	c.gitlinks = []string{"lib"}
	require.Equal(t, []string{"lib"}, mergeNames(nil, listingDifference(a, c)))
}

func TestCoarseTimestamps(t *testing.T) {
	require.False(t, coarseTimestamps(realDir(t)), "the temp folder is on APFS")
	require.True(t, coarseTimestamps(filepath.Join(realDir(t), "missing")), "unknown counts as coarse")
}

func TestWaitPast(t *testing.T) {
	start := time.Now()
	waitPast(start.Add(30 * time.Millisecond))
	require.GreaterOrEqual(t, time.Since(start), 30*time.Millisecond)
	before := time.Now()
	waitPast(before.Add(-time.Hour))
	require.Less(t, time.Since(before), 10*time.Millisecond)
}

func TestHostGitRunsInTheCLocale(t *testing.T) {
	t.Setenv("LANG", "de_DE.UTF-8")
	t.Setenv("LC_MESSAGES", "de_DE.UTF-8")
	t.Setenv("LANGUAGE", "de")
	env := hostRepoGitEnv()
	require.Contains(t, env, "LC_ALL=C")
	require.Contains(t, env, "LANGUAGE=C")
	for _, kv := range env {
		require.False(t, strings.HasPrefix(kv, "LANG=") || strings.HasPrefix(kv, "LC_MESSAGES="), kv)
	}
}

func TestRecordedCopyTreatsAPushFailedByAHostChangeAsAChange(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, "a", "1", 0o644)
	writeTestFile(t, dir, "b", "1", 0o644)
	h := newRecordHarness(t, dir)
	matcher, _ := readBubbleIgnore(dir)
	calls := 0
	push := func() ([]string, error) {
		calls++
		if calls == 1 {
			require.NoError(t, os.Remove(filepath.Join(dir, "b")))
			return nil, errors.New("rsync: b: No such file or directory")
		}
		out, err := exec.Command("rsync", "-a", "--delete", "--ignore-times", "--out-format="+sentPrefix+"%n", dir+"/", h.dest+"/").CombinedOutput()
		require.NoError(t, err, string(out))
		return sentNames(out), nil
	}
	require.NoError(t, runRecordedCopy(copyJob{vmName: "vm", cfg: h.cfg, lock: testLock(), source: dir, dest: h.dest, key: "main", matcher: matcher}, push))
	require.Equal(t, 2, calls)
	h.requireRecordMatchesCopy("main")

	calls = 0
	failing := func() ([]string, error) { calls++; return nil, errors.New("network down") }
	err := runRecordedCopy(copyJob{vmName: "vm", cfg: h.cfg, lock: testLock(), source: dir, dest: h.dest, key: "main", matcher: matcher}, failing)
	require.ErrorContains(t, err, "network down", "a push that failed while the host stayed still is reported as it is")
	require.Equal(t, 1, calls)
}

func TestMissingPaths(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, ".gitignore", "ign\n", 0o644)
	writeTestFile(t, dir, "a", "1", 0o644)
	writeTestFile(t, dir, "ign", "1", 0o644)
	host, err := listHostFiles(dir)
	require.NoError(t, err)
	p, err := probeCopy(dir, t.TempDir(), IgnoreMatcher{})
	require.NoError(t, err)
	require.Empty(t, missingPaths(dir, p, host))
	require.NoError(t, os.Remove(filepath.Join(dir, "a")))
	require.NoError(t, os.Remove(filepath.Join(dir, "ign")))
	require.Equal(t, []string{"a"}, missingPaths(dir, p, host), "only files git lists count")
}

func TestSentNames(t *testing.T) {
	out := []byte("bubble-sent:a\nrsync(123): warning: some/file vanished\nbubble-sent:dir/\nbubble-sent:n\\#012l\nbubble-sent:./b\n\n")
	require.Equal(t, []string{"a", "n\nl", "b"}, sentNames(out), "only prefixed lines are names, folders are skipped, and names are unescaped")
}

func TestRecordedCopyIgnoresNewFilesInNestedRepos(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, "a", "1", 0o644)
	inner := filepath.Join(dir, "inner")
	require.NoError(t, os.MkdirAll(inner, 0o755))
	gitIn(t, inner, "init", "-q")
	writeTestFile(t, inner, "x", "1", 0o644)
	h := newRecordHarness(t, dir)
	h.onPush = func(n int) {
		if n == 1 {
			writeTestFile(t, inner, "new", "1", 0o644)
		}
	}
	h.after = func(n int) {
		if n == 1 {
			require.NoError(t, os.Remove(filepath.Join(inner, "new")))
		}
	}
	require.NoError(t, h.copy("main"))
	require.Equal(t, 1, h.pushes, "nested repos are not in the snapshot, so their files are not changes")
}

func TestRecordedCopyInAPlainFolderRetriesAPushThatFailedOnAVanishedFile(t *testing.T) {
	dir := realDir(t)
	writeTestFile(t, dir, "a", "1", 0o644)
	writeTestFile(t, dir, "b", "1", 0o644)
	h := newRecordHarness(t, dir)
	matcher, _ := readBubbleIgnore(dir)
	calls := 0
	push := func() ([]string, error) {
		calls++
		if calls == 1 {
			require.NoError(t, os.Remove(filepath.Join(dir, "b")))
			return nil, errors.New("rsync: b: No such file or directory")
		}
		out, err := exec.Command("rsync", "-a", "--delete", "--ignore-times", "--out-format="+sentPrefix+"%n", dir+"/", h.dest+"/").CombinedOutput()
		require.NoError(t, err, string(out))
		return sentNames(out), nil
	}
	require.NoError(t, runRecordedCopy(copyJob{vmName: "vm", cfg: h.cfg, lock: testLock(), source: dir, dest: h.dest, key: "main", matcher: matcher}, push))
	require.Equal(t, 2, calls)
	h.requireRecordMatchesCopy("main")
}

func TestUnsentSnapshotFiles(t *testing.T) {
	snap := snapshotResult{files: []snapshotFile{
		{entry: visibleEntry{kind: 'f', name: "a"}},
		{entry: visibleEntry{kind: 'f', name: "b"}},
		{entry: visibleEntry{kind: 'l', name: "link"}},
	}}
	require.Equal(t, []string{"b"}, unsentSnapshotFiles(snap, []string{"a", "other"}), "every regular snapshot file must have been sent; links need not be")
	require.Empty(t, unsentSnapshotFiles(snap, []string{"a", "b"}))
}

func TestOnlyVanishedFiles(t *testing.T) {
	exit := func(code int) error {
		err := exec.Command("sh", "-c", fmt.Sprintf("exit %d", code)).Run()
		require.Error(t, err)
		return err
	}
	vanished := []byte("bubble-sent:a\nrsync(1): error: build/x: open (2) in /p: No such file or directory\n")
	require.True(t, onlyVanishedFiles(vanished, exit(23)))
	require.True(t, onlyVanishedFiles(vanished, exit(24)))
	require.False(t, onlyVanishedFiles(vanished, exit(12)), "other exit codes are real failures")
	require.False(t, onlyVanishedFiles(vanished, errors.New("x")))
	require.False(t, onlyVanishedFiles([]byte("rsync(1): error: a: Permission denied\n"+string(vanished)), exit(23)), "any other error makes it a failure")
	require.False(t, onlyVanishedFiles([]byte("bubble-sent:a\n"), exit(23)), "exit 23 with no vanished file is a failure")
}

func TestProbeToleratesFilesVanishingWhileItLists(t *testing.T) {
	dir := realDir(t)
	writeTestFile(t, dir, "a", "1", 0o644)
	orig := runRsyncList
	t.Cleanup(func() { runRsyncList = orig })
	runRsyncList = func(args ...string) ([]byte, []byte, error) {
		stdout, _, _ := orig(args...)
		err := exec.Command("sh", "-c", "exit 23").Run()
		return append(stdout, []byte("gone\n")...), []byte("rsync(1): error: gone: open (2) in /x: No such file or directory\n"), err
	}
	p, err := probeCopy(dir, t.TempDir(), IgnoreMatcher{})
	require.NoError(t, err)
	require.Equal(t, []string{"gone"}, p.vanished)
	runRsyncList = func(args ...string) ([]byte, []byte, error) {
		err := exec.Command("sh", "-c", "exit 23").Run()
		return nil, []byte("rsync(1): error: a: Permission denied\n"), err
	}
	_, err = probeCopy(dir, t.TempDir(), IgnoreMatcher{})
	require.ErrorContains(t, err, "Permission denied")
}

func TestHostListingFoldsCaseWhenGitIgnoresIt(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, "Src/a.go", "x", 0o644)
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "config", "core.ignorecase", "true")
	h, err := listHostFiles(dir)
	require.NoError(t, err)
	require.True(t, h.lists("src/a.go"))
	gitIn(t, dir, "config", "core.ignorecase", "false")
	h, err = listHostFiles(dir)
	require.NoError(t, err)
	require.False(t, h.lists("src/a.go"), "a case-sensitive repo does not fold")
	require.True(t, h.lists("Src/a.go"))
}

func TestRecordedCopyRefusesWhenRsyncSkippedASnapshotFile(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, "a", "1", 0o644)
	writeTestFile(t, dir, "b", "1", 0o644)
	h := newRecordHarness(t, dir)
	matcher, _ := readBubbleIgnore(dir)
	push := func() ([]string, error) {
		out, err := exec.Command("rsync", "-a", "--delete", "--ignore-times", "--exclude=/b", "--out-format="+sentPrefix+"%n", dir+"/", h.dest+"/").CombinedOutput()
		require.NoError(t, err, string(out))
		return sentNames(out), nil
	}
	err := runRecordedCopy(copyJob{vmName: "vm", cfg: h.cfg, lock: testLock(), source: dir, dest: h.dest, key: "main", matcher: matcher}, push)
	var changed *copyChangedError
	require.ErrorAs(t, err, &changed, "a snapshot file rsync never sent may differ in the copy")
	require.Equal(t, []string{"b"}, changed.names)
}
