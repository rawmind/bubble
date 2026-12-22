package vm

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func writeRepoFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644))
	}
}

func nulList(names ...string) string {
	if len(names) == 0 {
		return ""
	}
	return strings.Join(names, "\x00") + "\x00"
}

func splitNul(data []byte) []string {
	names := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
	sort.Strings(names)
	return names
}

func hiddenFor(t *testing.T, dir string) []byte {
	t.Helper()
	matcher, err := readBubbleIgnore(dir)
	require.NoError(t, err)
	hidden, err := hiddenTrackedPaths(dir, matcher)
	require.NoError(t, err)
	return hidden
}

func TestHiddenTrackedPathsAreTheTrackedFilesTheCopyLeavesOut(t *testing.T) {
	skipIfNoGit(t)
	dir := t.TempDir()
	initGitRepo(t, dir)
	writeRepoFiles(t, dir, map[string]string{
		"keep.txt":           "k\n",
		"config/local.json":  "secret\n",
		"config/shared.json": "s\n",
		"vendor/a.txt":       "a\n",
		"vendor/keep.txt":    "v\n",
		"sp ace.txt":         "x\n",
		"q\"uote.txt":        "q\n",
		"back\\slash.txt":    "b\n",
		"tab\there.txt":      "t\n",
		"dropped.txt":        "d\n",
		".bubbleignore":      "!vendor/keep.txt\nconfig/local.json\nvendor/*\nsp ace.txt\nq\"uote.txt\nback\\slash.txt\ntab\there.txt\ndropped.txt\n",
	})
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "base")
	runGit(t, dir, "rm", "-q", "--cached", "dropped.txt")
	writeRepoFiles(t, dir, map[string]string{"config/untracked.json": "u\n"})

	require.Equal(t, []string{"back\\slash.txt", "config/local.json", "dropped.txt", "q\"uote.txt", "sp ace.txt", "tab\there.txt", "vendor/a.txt"}, splitNul(hiddenFor(t, dir)),
		"tracked in the index or at HEAD, left out by the copy's own rules, includes respected")
}

func TestHiddenTrackedPathsWithoutExcludesAsksNoOne(t *testing.T) {
	orig := runRsyncList
	t.Cleanup(func() { runRsyncList = orig })
	runRsyncList = func(...string) ([]byte, error) {
		t.Fatal("no exclude rule means nothing is left out, so there is nothing to ask rsync")
		return nil, nil
	}
	hidden, err := hiddenTrackedPaths(t.TempDir(), IgnoreMatcher{})
	require.NoError(t, err)
	require.Nil(t, hidden)
}

func TestHiddenTrackedPathsNamesWhyRsyncFailed(t *testing.T) {
	origList, origTracked := runRsyncList, runHostGitTracked
	t.Cleanup(func() { runRsyncList, runHostGitTracked = origList, origTracked })
	runHostGitTracked = func(string) ([]byte, error) { return []byte("a\x00"), nil }
	runRsyncList = func(...string) ([]byte, error) {
		return exec.Command("sh", "-c", "echo 'rsync: bad filter' >&2; exit 3").Output()
	}
	_, err := hiddenTrackedPaths(t.TempDir(), IgnoreMatcher{excludes: []string{"x"}})
	require.ErrorContains(t, err, "could not work out which files .bubbleignore keeps out of")
	require.ErrorContains(t, err, "rsync: bad filter")

	runHostGitTracked = func(string) ([]byte, error) { return nil, errors.New("not a git repository") }
	_, err = hiddenTrackedPaths(t.TempDir(), IgnoreMatcher{excludes: []string{"x"}})
	require.ErrorContains(t, err, "not a git repository")
}

func TestHiddenTrackedPathsOutsideGitIsEmpty(t *testing.T) {
	skipIfNoGit(t)
	dir := t.TempDir()
	writeRepoFiles(t, dir, map[string]string{"a.txt": "a\n", ".bubbleignore": "a.txt\n"})
	require.Empty(t, hiddenFor(t, dir), "a folder outside git tracks nothing, so nothing can look deleted")
}

func TestUnescapeRsyncName(t *testing.T) {
	require.Equal(t, "a\x1bb", unescapeRsyncName("a\\#033b"))
	require.Equal(t, "plain\\name", unescapeRsyncName("plain\\name"))
	require.Equal(t, "short\\#03", unescapeRsyncName("short\\#03"))
	require.Equal(t, "not\\#089", unescapeRsyncName("not\\#089"))
}

func TestTheCopyRecordsWhatItLeftOut(t *testing.T) {
	skipIfNoGit(t)
	routeShellOutputToShellExec(t)
	origExec, origPush := runShellExec, runRsyncPush
	t.Cleanup(func() { runShellExec, runRsyncPush = origExec, origPush })
	stageFakeLimaSSHConfig(t, SharedVMName)
	cfg := sharedSyncTestConfig(t, "bubble-alpha-1111111111111111")
	runShellExec = func(_ string, args ...string) ([]byte, error) {
		if len(args) >= 3 && args[2] == "echo $HOME" {
			return []byte("/home/lima\n"), nil
		}
		return nil, nil
	}
	pushFails := false
	runRsyncPush = func(...string) ([]byte, error) {
		if pushFails {
			return []byte("boom"), errors.New("exit status 1")
		}
		return nil, nil
	}

	dir := t.TempDir()
	initGitRepo(t, dir)
	writeRepoFiles(t, dir, map[string]string{"a.txt": "a\n", "local.json": "s\n", ".bubbleignore": "local.json\n"})
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "base")

	require.NoError(t, syncWorkspace(SharedVMName, cfg, dir))
	recorded, err := os.ReadFile(hiddenListPath(cfg, ""))
	require.NoError(t, err)
	require.Equal(t, nulList("local.json"), string(recorded))

	writeRepoFiles(t, dir, map[string]string{".bubbleignore": "a.txt\n"})
	got, err := recordedHiddenPaths(cfg, "", dir)
	require.NoError(t, err)
	require.Equal(t, nulList("local.json"), string(got), "export uses what the copy left out, not today's .bubbleignore")

	pushFails = true
	require.Error(t, syncWorkspace(SharedVMName, cfg, dir))
	_, err = os.Stat(hiddenListPath(cfg, ""))
	require.True(t, os.IsNotExist(err), "a failed copy leaves no record of the old one")
	got, err = recordedHiddenPaths(cfg, "", dir)
	require.NoError(t, err)
	require.Equal(t, nulList("a.txt"), string(got), "without a record, the current rules are used")

	require.Equal(t, filepath.Join(cfg.SandboxDir, "hidden", "repo-libs+b.list"), hiddenListPath(cfg, "libs/b"))
}

type sandboxRepo struct {
	t        *testing.T
	dir      string
	hostHEAD string
}

func newSandboxRepo(t *testing.T, files map[string]string) sandboxRepo {
	t.Helper()
	skipIfNoGit(t)
	dir := t.TempDir()
	initGitRepo(t, dir)
	runGit(t, dir, "config", "user.email", "t@example.com")
	runGit(t, dir, "config", "user.name", "t")
	writeRepoFiles(t, dir, files)
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "base")
	return sandboxRepo{t: t, dir: dir, hostHEAD: runGit(t, dir, "rev-parse", "HEAD")}
}

func (r sandboxRepo) remove(names ...string) {
	for _, n := range names {
		require.NoError(r.t, os.Remove(filepath.Join(r.dir, n)))
	}
}

func (r sandboxRepo) export(hidden ...string) (string, string) {
	before := runGit(r.t, r.dir, "status", "--porcelain")
	beforeIndex := runGit(r.t, r.dir, "ls-files", "-s", "-v")
	patch, diag := runExportScriptWithHidden(r.t, r.dir, r.hostHEAD, nulList(hidden...))
	require.Equal(r.t, before, runGit(r.t, r.dir, "status", "--porcelain"), "the agent's own index stays as it was")
	require.Equal(r.t, beforeIndex, runGit(r.t, r.dir, "ls-files", "-s", "-v"))
	leftovers, err := filepath.Glob(filepath.Join(r.dir, ".git", "bubble-export-*"))
	require.NoError(r.t, err)
	require.Empty(r.t, leftovers)
	return patch, diag
}

func TestExportKeepsFilesTheCopyLeftOut(t *testing.T) {
	r := newSandboxRepo(t, map[string]string{"hidden.json": "h\n", "gone.txt": "g\n", "back.json": "b\n", "keep.txt": "k\n"})
	r.remove("hidden.json", "gone.txt", "back.json")
	writeRepoFiles(t, r.dir, map[string]string{"back.json": "the agent wrote this\n"})

	patch, diag := r.export("hidden.json", "back.json", "not-in-head.json")
	require.NotContains(t, patch, "hidden.json", "a file the copy left out is not a deletion")
	require.Contains(t, patch, "gone.txt", "a file the agent deleted still exports as deleted")
	require.Contains(t, patch, "+the agent wrote this", "a file the agent wrote at a left-out path still exports")
	require.Equal(t, 1, parseHiddenKept(diag))
	stat, untracked := parseExportSummary(diag)
	require.NotContains(t, stat+untracked, hiddenMarker)
}

func TestExportKeepsLeftOutFilesWhenTheAgentCommits(t *testing.T) {
	r := newSandboxRepo(t, map[string]string{"hidden.json": "h\n", "keep.txt": "k\n"})
	r.remove("hidden.json")
	writeRepoFiles(t, r.dir, map[string]string{"keep.txt": "changed\n"})
	runGit(t, r.dir, "add", "-A")
	runGit(t, r.dir, "commit", "-q", "-m", "agent commit")

	patch, _ := r.export("hidden.json")
	require.NotContains(t, patch, "hidden.json", "committing the missing file as deleted must not export a deletion")
	require.Contains(t, patch, "+changed")
}

func TestExportOfALeftOutFileComparesWithTheHostCommit(t *testing.T) {
	r := newSandboxRepo(t, map[string]string{"hidden.json": "s\n", "keep.txt": "k\n"})
	writeRepoFiles(t, r.dir, map[string]string{"hidden.json": "s2\n", "new-hidden.json": "n\n", "forged.json": "x\n"})
	runGit(t, r.dir, "add", "hidden.json", "new-hidden.json")
	r.remove("hidden.json", "new-hidden.json", "forged.json")
	forged := exec.Command("sh", "-c", "printf 'agent content\\n' | git hash-object -w --stdin")
	forged.Dir = r.dir
	sha, err := forged.Output()
	require.NoError(t, err)
	runGit(t, r.dir, "update-index", "--add", "--cacheinfo", "100644,"+strings.TrimSpace(string(sha))+",forged.json")

	patch, diag := r.export("hidden.json", "new-hidden.json", "forged.json")
	require.Empty(t, strings.TrimSpace(patch), "staged content at left-out paths is not the agent's work in the worktree: %s", patch)
	require.Equal(t, 1, parseHiddenKept(diag))
}

func TestExportKeepsLeftOutFilesWithOddNames(t *testing.T) {
	names := []string{"q\"uote.txt", "back\\slash.txt", "tab\there.txt", " lead.txt", "-dash.txt", "é.txt"}
	files := map[string]string{"keep.txt": "k\n"}
	for _, n := range names {
		files[n] = "x\n"
	}
	r := newSandboxRepo(t, files)
	r.remove(names...)

	patch, diag := r.export(names...)
	require.Empty(t, strings.TrimSpace(patch), patch)
	require.Equal(t, len(names), parseHiddenKept(diag))
}

func TestExportWithoutLeftOutFilesReportsNone(t *testing.T) {
	r := newSandboxRepo(t, map[string]string{"keep.txt": "k\n"})
	r.remove("keep.txt")
	patch, diag := r.export()
	require.Contains(t, patch, "keep.txt")
	require.Equal(t, 0, parseHiddenKept(diag))
}

func TestExportSendsTheRecordedListToTheContainer(t *testing.T) {
	cfg := multiExportConfig(t)
	s := &multiExportStub{patches: map[string]string{"app": "diff app\n"}, stats: map[string]string{"app": " 1 file changed"}}
	stubMultiExport(t, s)
	require.NoError(t, writeHiddenList(hiddenListPath(cfg, ""), []byte(nulList("main-secret"))))
	require.NoError(t, writeHiddenList(hiddenListPath(cfg, "libs/b"), []byte(nulList("b-secret"))))
	var stdins []string
	inner := runExportContainer
	runExportContainer = func(name string, stdin []byte, args ...string) ([]byte, []byte, error) {
		stdins = append(stdins, string(stdin))
		return inner(name, stdin, args...)
	}
	require.NoError(t, writeHiddenList(hiddenListPath(cfg, "lib"), nil))
	var buf strings.Builder
	require.NoError(t, ExportChanges(cfg.Name, cfg, "/src/app", ExportOptions{InfoWriter: &buf}))
	require.ElementsMatch(t, []string{nulList("main-secret"), "", nulList("b-secret")}, stdins)
}
