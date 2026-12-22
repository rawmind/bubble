package vm

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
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

func (r sandboxRepo) exportFails(hidden ...string) string {
	r.t.Helper()
	args := buildExportContainerArgs("/guest/workspace", "/work", r.hostHEAD, "wanderer", "bubble-testproj-0000000000000000", "bubble-agent", false, false)
	cmd := exec.Command("sh", "-c", args[len(args)-1])
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(), "HOST_HEAD="+r.hostHEAD, "NO_UNTRACKED=", "DRY_RUN=")
	cmd.Stdin = strings.NewReader(nulList(hidden...))
	var stderr strings.Builder
	cmd.Stderr = &stderr
	err := cmd.Run()
	require.Error(r.t, err)
	leftovers, globErr := filepath.Glob(filepath.Join(r.dir, ".git", "bubble-export-*"))
	require.NoError(r.t, globErr)
	require.Empty(r.t, leftovers)
	return stderr.String()
}

func TestExportKeepsLeftOutFilesWithoutAnIndex(t *testing.T) {
	r := newSandboxRepo(t, map[string]string{"hidden.json": "h\n", "gone.txt": "g\n", "keep.txt": "k\n"})
	r.remove("hidden.json", "gone.txt")
	writeRepoFiles(t, r.dir, map[string]string{"keep.txt": "edited\n"})
	require.NoError(t, os.Remove(filepath.Join(r.dir, ".git", "index")))

	patch, diag := runExportScriptWithHidden(t, r.dir, r.hostHEAD, nulList("hidden.json"))
	require.NotContains(t, patch, "hidden.json", "removing the index must not turn the protection off")
	require.Contains(t, patch, "gone.txt")
	require.Contains(t, patch, "+edited")
	require.Equal(t, 1, parseHiddenKept(diag))
}

func TestExportStopsWhenSomethingSitsWhereALeftOutFolderWas(t *testing.T) {
	for name, setup := range map[string]func(dir string){
		"untracked file": func(dir string) {
			writeRepoFiles(t, dir, map[string]string{"secrets": "agent file\n"})
		},
		"staged file": func(dir string) {
			writeRepoFiles(t, dir, map[string]string{"secrets": "agent file\n"})
			runGit(t, dir, "add", "secrets")
		},
		"symlink to another folder": func(dir string) {
			writeRepoFiles(t, dir, map[string]string{"other/a": "x\n"})
			require.NoError(t, os.Symlink("other", filepath.Join(dir, "secrets")))
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newSandboxRepo(t, map[string]string{"secrets/a": "a\n", "secrets/b": "b\n", "keep.txt": "k\n"})
			require.NoError(t, os.RemoveAll(filepath.Join(r.dir, "secrets")))
			setup(r.dir)
			diag := r.exportFails("secrets/a", "secrets/b")
			require.Equal(t, "secrets", hiddenConflict(diag), diag)
		})
	}
}

func caseInsensitiveFS(t *testing.T, dir string) bool {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "CaseProbe"), nil, 0o644))
	defer os.Remove(filepath.Join(dir, "CaseProbe"))
	_, err := os.Lstat(filepath.Join(dir, "caseprobe"))
	return err == nil
}

func realPatch(t *testing.T, files map[string]string, change func(dir string)) string {
	t.Helper()
	r := newSandboxRepo(t, files)
	change(r.dir)
	runGit(t, r.dir, "add", "-A")
	return runGit(t, r.dir, "diff", "--cached", "--binary", "--no-renames", "--src-prefix=a/", "--dst-prefix=b/", r.hostHEAD) + "\n\n"
}

func TestNoPatchMayChangeAFileTheSandboxNeverHad(t *testing.T) {
	skipIfNoGit(t)
	host := t.TempDir()
	writeRepoFiles(t, host, map[string]string{
		"Secret.txt": "a\nb\n", "Keys/id": "k\n", "caf\u00e9.txt": "c\n", "\"q\"": "q\n",
		"m.sh": "x\n", "bin.dat": "\x00\x01", "other.txt": "o\n", "gone.txt": "g\n",
	})
	hidden := []byte(nulList("Secret.txt", "Keys/id", "caf\u00e9.txt", "\"q\"", "m.sh", "bin.dat", "gone.txt"))
	require.NoError(t, os.Remove(filepath.Join(host, "gone.txt")))

	del := func(p string) string {
		return "diff --git a/" + p + " b/" + p + "\ndeleted file mode 100644\n--- a/" + p + "\n+++ /dev/null\n@@ -1 +0,0 @@\n-x\n"
	}
	refused := map[string]string{
		"exact name":         del("Secret.txt"),
		"emptying hunk":      "diff --git a/Secret.txt b/Secret.txt\n--- a/Secret.txt\n+++ b/Secret.txt\n@@ -1,2 +0,0 @@\n-a\n-b\n",
		"headerless delete":  "--- a/Secret.txt\n+++ /dev/null\n@@ -1,2 +0,0 @@\n-a\n-b\n",
		"other prefixes":     "diff --git x/Secret.txt y/Secret.txt\ndeleted file mode 100644\n--- x/Secret.txt\n+++ /dev/null\n@@ -1 +0,0 @@\n-x\n",
		"name with quotes":   del("\"q\""),
		"mode change":        realPatch(t, map[string]string{"m.sh": "x\n"}, func(d string) { require.NoError(t, os.Chmod(filepath.Join(d, "m.sh"), 0o755)) }),
		"binary change":      realPatch(t, map[string]string{"bin.dat": "\x00\x01"}, func(d string) { writeRepoFiles(t, d, map[string]string{"bin.dat": "\x00\x02"}) }),
		"agent wrote a stub": realPatch(t, map[string]string{"Keys/id": "k\n"}, func(d string) { writeRepoFiles(t, d, map[string]string{"Keys/id": "stub\n"}) }),
		"one of several":     del("other.txt") + del("Keys/id"),
	}
	if caseInsensitiveFS(t, host) {
		refused["case variant"] = del("secret.txt")
		refused["folder case variant"] = del("keys/id")
		refused["decomposed name"] = del("cafe\u0301.txt")
	}
	for name, patch := range refused {
		t.Run(name, func(t *testing.T) {
			err := refuseHiddenChanges([]byte(patch), hidden, host, " of repo lib")
			require.ErrorContains(t, err, "the patch of repo lib from the sandbox changes")
			require.ErrorContains(t, err, "nothing was written")
		})
	}

	for name, patch := range map[string]string{
		"a file the agent could see":       del("other.txt"),
		"a hidden file gone from the host": del("gone.txt"),
		"a new file":                       "diff --git a/new.txt b/new.txt\nnew file mode 100644\n--- /dev/null\n+++ b/new.txt\n@@ -0,0 +1 @@\n+n\n",
	} {
		t.Run("allowed: "+name, func(t *testing.T) {
			require.NoError(t, refuseHiddenChanges([]byte(patch), hidden, host, ""))
		})
	}

	require.ErrorContains(t, refuseHiddenChanges([]byte("not a patch\n"), hidden, host, ""), "could not read the patch")
}

func TestExportIgnoresReplaceRefs(t *testing.T) {
	args := strings.Join(buildExportContainerArgs("/guest/workspace", "/work", strings.Repeat("d", 40), "wanderer", "bubble-testproj-0000000000000000", "bubble-agent", false, false), " ")
	require.Contains(t, args, "-e GIT_NO_REPLACE_OBJECTS=1 ", "a replace ref in the sandbox must not change what the host commit looks like")

	r := newSandboxRepo(t, map[string]string{"Secret.txt": "s\n", "Keys/id": "k\n", "keep.txt": "k\n"})
	tree := exec.Command("sh", "-c", "git mktree </dev/null")
	tree.Dir = r.dir
	empty, err := tree.Output()
	require.NoError(t, err)
	fake := strings.TrimSpace(runGit(t, r.dir, "commit-tree", strings.TrimSpace(string(empty)), "-m", "fake"))
	runGit(t, r.dir, "replace", r.hostHEAD, fake)
	r.remove("Secret.txt", "Keys/id")

	t.Setenv("GIT_NO_REPLACE_OBJECTS", "1")
	patch, diag := r.export("Secret.txt", "Keys/id")
	require.Empty(t, strings.TrimSpace(patch), patch)
	require.Equal(t, 2, parseHiddenKept(diag))
}

func TestExportOfSeveralReposRefusesAChangedLeftOutFile(t *testing.T) {
	cfg := multiExportConfig(t)
	host := t.TempDir()
	writeRepoFiles(t, host, map[string]string{"config/local.json": "s\n"})
	cfg.AddedRepos[0].Path = host
	s := &multiExportStub{
		patches: map[string]string{"app": "diff app\n", "lib": "delete config/LOCAL.json\n"},
		stats:   map[string]string{"app": " 1 file changed", "lib": " 1 file changed"},
	}
	stubMultiExport(t, s)
	if !caseInsensitiveFS(t, host) {
		s.patches["lib"] = "delete config/local.json\n"
	}
	require.NoError(t, writeHiddenList(hiddenListPath(cfg, "lib"), []byte(nulList("config/local.json"))))
	var buf strings.Builder
	err := ExportChanges(cfg.Name, cfg, "/src/app", ExportOptions{Apply: true, InfoWriter: &buf})
	require.ErrorContains(t, err, "the patch of repo lib from the sandbox changes config/")
	_, statErr := os.Stat(filepath.Join(cfg.OutputDir(), "lib.patch"))
	require.True(t, os.IsNotExist(statErr))
	require.Empty(t, s.applied)
}

func TestHiddenTrackedPathsMatchesFilesNotNames(t *testing.T) {
	skipIfNoGit(t)
	dir := t.TempDir()
	initGitRepo(t, dir)
	writeRepoFiles(t, dir, map[string]string{"README.md": "r\n", "h.json": "h\n", ".bubbleignore": "*.json\n"})
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "base")
	require.NoError(t, os.Link(filepath.Join(dir, "h.json"), filepath.Join(dir, "copy.txt")))
	if caseInsensitiveFS(t, dir) {
		require.NoError(t, os.Rename(filepath.Join(dir, "README.md"), filepath.Join(dir, "Readme.md")))
	}
	require.Equal(t, []string{"h.json"}, splitNul(hiddenFor(t, dir)), "a copied file is not hidden whatever case its name takes, and a hidden file stays hidden even with a copied hard link")
}

func TestHiddenTrackedPathsSkipsFilesGoneFromTheHost(t *testing.T) {
	skipIfNoGit(t)
	dir := t.TempDir()
	initGitRepo(t, dir)
	writeRepoFiles(t, dir, map[string]string{"a.json": "a\n", "b.json": "b\n", ".bubbleignore": "*.json\n"})
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "base")
	require.NoError(t, os.Remove(filepath.Join(dir, "b.json")))
	require.Equal(t, []string{"a.json"}, splitNul(hiddenFor(t, dir)), "a file already gone from the host has nothing to protect")
}

func TestHiddenTrackedPathsMatchesDecomposedNames(t *testing.T) {
	skipIfNoGit(t)
	if runtime.GOOS != "darwin" {
		t.Skip("macOS stores names in either Unicode form and git reports them composed")
	}
	dir := t.TempDir()
	initGitRepo(t, dir)
	writeRepoFiles(t, dir, map[string]string{"cafe\u0301.txt": "c\n", "x.json": "x\n", ".bubbleignore": "*.json\n"})
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "base")
	require.Equal(t, []string{"x.json"}, splitNul(hiddenFor(t, dir)), "a copied file is not hidden whatever form its name takes")
}

func TestAFailedProbeKeepsTheOldRecord(t *testing.T) {
	routeShellOutputToShellExec(t)
	origExec, origPush, origTracked := runShellExec, runRsyncPush, runHostGitTracked
	t.Cleanup(func() { runShellExec, runRsyncPush, runHostGitTracked = origExec, origPush, origTracked })
	stageFakeLimaSSHConfig(t, SharedVMName)
	cfg := sharedSyncTestConfig(t, "bubble-alpha-1111111111111111")
	runShellExec = func(_ string, args ...string) ([]byte, error) {
		if len(args) >= 3 && args[2] == "echo $HOME" {
			return []byte("/home/lima\n"), nil
		}
		return nil, nil
	}
	runRsyncPush = func(...string) ([]byte, error) { return nil, nil }
	runHostGitTracked = func(string) ([]byte, error) { return nil, errors.New("git broke") }
	dir := t.TempDir()
	writeRepoFiles(t, dir, map[string]string{".bubbleignore": "x\n"})
	require.NoError(t, writeHiddenList(hiddenListPath(cfg, ""), []byte(nulList("old"))))

	require.ErrorContains(t, syncWorkspace(SharedVMName, cfg, dir), "git broke")
	recorded, err := os.ReadFile(hiddenListPath(cfg, ""))
	require.NoError(t, err)
	require.Equal(t, nulList("old"), string(recorded), "the copy did not start, so the old copy and its record stay")
}

func TestExportHandlesAListTooLongForOneCommand(t *testing.T) {
	r := newSandboxRepo(t, map[string]string{"hidden.json": "h\n", "keep.txt": "k\n"})
	r.remove("hidden.json")
	names := []string{"hidden.json"}
	for i := 0; i < 20000; i++ {
		names = append(names, "not/in/the/host/commit/but/listed/anyway/with/a/long/name-"+strings.Repeat("x", 20)+"-"+strconv.Itoa(i))
	}
	patch, diag := r.export(names...)
	require.Empty(t, strings.TrimSpace(patch))
	require.Equal(t, 1, parseHiddenKept(diag))
}

func TestTheHiddenCountCannotBeForgedByAFileName(t *testing.T) {
	raw := " 1 file changed\n" + untrackedMarker + "\n" + hiddenMarker + " 99\n" + hiddenMarker + "        2\n"
	require.Equal(t, 2, parseHiddenKept(raw))
	_, untracked := parseExportSummary(raw)
	require.Contains(t, untracked, hiddenMarker+" 99", "a file named like the marker is listed as a file")
}
