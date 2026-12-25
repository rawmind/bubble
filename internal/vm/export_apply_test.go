package vm

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
)

func caseInsensitive(t *testing.T, dir string) bool {
	t.Helper()
	p := filepath.Join(dir, ".case-probe")
	require.NoError(t, os.WriteFile(p, nil, 0o600))
	defer os.Remove(p)
	_, err := os.Lstat(filepath.Join(dir, ".CASE-PROBE"))
	return err == nil
}

func (h *exportHarness) addRepo(name string) (host, sandbox string) {
	h.t.Helper()
	host = hostRepoForRecordTest(h.t)
	runGit(h.t, host, "config", "user.email", "bubble-test@example.com")
	runGit(h.t, host, "config", "user.name", "bubble-test")
	h.cfg.AddedRepos = append(h.cfg.AddedRepos, config.Repo{Name: name, Path: host, Writable: true})
	sandbox = realTestDir(h.t)
	h.sources[h.vmPath(name)] = sandbox
	if !h.probeStubbed {
		h.probeStubbed = true
		orig := probeAddedRepos
		h.t.Cleanup(func() { probeAddedRepos = orig })
		probeAddedRepos = func(_ string, cfg config.Config) (map[string]addedRepoState, error) {
			states := map[string]addedRepoState{}
			for _, r := range cfg.AddedRepos {
				states[r.Name] = addedRepoState{copied: true, source: r.Path}
			}
			return states, nil
		}
	}
	return host, sandbox
}

func TestApplyChangesTheHostAndMovesTheRecord(t *testing.T) {
	h := basicHarness(t)
	t0 := recordTree(t, h, "main")
	h.write(h.sandbox, "src/a.go", "package applied\n")
	h.write(h.sandbox, "new.txt", "n\n")
	info, _, err := h.export(ExportOptions{Apply: true})
	require.NoError(t, err)
	require.Contains(t, info, "changes applied")
	require.Equal(t, "package applied\n", readFile(t, filepath.Join(h.host, "src/a.go")))
	require.Equal(t, "n\n", readFile(t, filepath.Join(h.host, "new.txt")))
	require.NotEqual(t, t0, recordTree(t, h, "main"))
	require.NoFileExists(t, filepath.Join(copyRecordDir(h.cfg, "main"), "apply-started"))

	h.pulled = nil
	again, _, err := h.export(ExportOptions{})
	require.NoError(t, err)
	require.Contains(t, again, "no changes", "what was applied is not exported twice")
	require.Empty(t, h.pulled, "the listing saved by the apply is the next export's hint")
}

func TestApplyRefusesWhenTheHostMovedUnderThePatch(t *testing.T) {
	h := basicHarness(t)
	t0 := recordTree(t, h, "main")
	h.write(h.sandbox, "src/a.go", "package sandbox\n")
	h.write(h.host, "src/a.go", "package host\n")
	_, _, err := h.export(ExportOptions{Apply: true})
	require.ErrorContains(t, err, "cannot apply cleanly — no host repo was changed")
	require.Equal(t, "package host\n", readFile(t, filepath.Join(h.host, "src/a.go")))
	require.Equal(t, t0, recordTree(t, h, "main"))
	require.FileExists(t, h.cfg.PatchFilePath(), "the patch is kept to apply by hand")
}

func TestAFailedApplyLeavesAMarkerUntilSettled(t *testing.T) {
	h := basicHarness(t)
	t0 := recordTree(t, h, "main")
	h.write(h.sandbox, "src/a.go", "package sandbox\n")
	h.failApply = true
	_, _, err := h.export(ExportOptions{Apply: true})
	require.ErrorContains(t, err, "failed part way")
	require.ErrorContains(t, err, `"src/a.go": old`)
	require.ErrorContains(t, err, "--pending=dropped")
	h.failApply = false

	_, _, err = h.export(ExportOptions{})
	require.ErrorContains(t, err, "did not finish", "no export runs over an unfinished apply")
	_, _, err = h.export(ExportOptions{Apply: true})
	require.ErrorContains(t, err, "did not finish")

	info, _, err := h.export(ExportOptions{Pending: PendingDropped})
	require.NoError(t, err)
	require.Contains(t, info, "marked as dropped")
	require.Equal(t, t0, recordTree(t, h, "main"))
	require.Contains(t, h.patch(ExportOptions{}), "+package sandbox", "after dropping, the change is still exported")

	h.failApply = true
	_, _, err = h.export(ExportOptions{Apply: true})
	require.Error(t, err)
	h.failApply = false
	runGit(t, h.host, "apply", h.cfg.PatchFilePath())
	info, _, err = h.export(ExportOptions{Pending: PendingApplied})
	require.NoError(t, err)
	require.Contains(t, info, "marked as applied")
	require.NotEqual(t, t0, recordTree(t, h, "main"))
	again, _, err := h.export(ExportOptions{})
	require.NoError(t, err)
	require.Contains(t, again, "no changes")

	info, _, err = h.export(ExportOptions{Pending: PendingApplied})
	require.NoError(t, err)
	require.Contains(t, info, "no unfinished apply")
}

func TestApplyRefusesDeletionsGitCannotUndo(t *testing.T) {
	h := basicHarness(t)
	h.write(h.host, "notes.txt", "only here\n")
	h.copyIn()
	require.NoError(t, os.Remove(filepath.Join(h.sandbox, "notes.txt")))
	require.NoError(t, os.Remove(filepath.Join(h.sandbox, "src/b.go")))
	_, stderr, err := h.export(ExportOptions{Apply: true})
	require.ErrorContains(t, err, "git cannot bring back")
	require.Contains(t, stderr, `"notes.txt" (untracked)`)
	require.NotContains(t, stderr, `"src/b.go"`, "a committed clean file can be restored from git")
	require.FileExists(t, filepath.Join(h.host, "notes.txt"))
	require.FileExists(t, filepath.Join(h.host, "src/b.go"))

	_, _, err = h.export(ExportOptions{Apply: true, AllowDelete: true})
	require.NoError(t, err)
	require.NoFileExists(t, filepath.Join(h.host, "notes.txt"))
	require.NoFileExists(t, filepath.Join(h.host, "src/b.go"))
}

func TestExportNamesDeletionsGitCannotUndoWhenWritingThePatch(t *testing.T) {
	h := basicHarness(t)
	h.write(h.host, "notes.txt", "only here\n")
	h.copyIn()
	require.NoError(t, os.Remove(filepath.Join(h.sandbox, "notes.txt")))
	_, stderr, err := h.export(ExportOptions{})
	require.NoError(t, err)
	require.Contains(t, stderr, `"notes.txt" (untracked)`)
}

func TestExportRefusesNewFilesThatWouldLandOnHiddenHostFiles(t *testing.T) {
	h := newExportHarness(t)
	if !caseInsensitive(t, h.host) {
		t.Skip("needs a case-insensitive host file system")
	}
	h.write(h.host, ".bubbleignore", ".env\nsecret/\n")
	h.write(h.host, ".env", "TOKEN=host\n")
	h.write(h.host, "secret/key.pem", "k\n")
	h.write(h.host, "a.txt", "a\n")
	h.commitAll()
	h.copyIn()
	require.NoFileExists(t, filepath.Join(h.sandbox, ".env"))

	h.write(h.sandbox, ".ENV", "TOKEN=agent\n")
	_, _, err := h.export(ExportOptions{})
	require.ErrorContains(t, err, `".ENV"`)
	require.ErrorContains(t, err, "cannot be applied safely")
	require.NoError(t, os.Remove(filepath.Join(h.sandbox, ".ENV")))

	h.write(h.sandbox, "Secret/new.pem", "agent\n")
	_, _, err = h.export(ExportOptions{})
	require.ErrorContains(t, err, `"Secret/new.pem"`)
	require.Equal(t, "TOKEN=host\n", readFile(t, filepath.Join(h.host, ".env")))
}

func TestExportLeavesOutNewFilesTheRulesHide(t *testing.T) {
	h := newExportHarness(t)
	h.write(h.host, ".bubbleignore", ".env\nsecret/\n")
	h.write(h.host, "a.txt", "a\n")
	h.commitAll()
	h.copyIn()
	h.write(h.sandbox, ".env", "TOKEN=agent\n")
	h.write(h.sandbox, "secret/new", "x\n")
	_, stderr, err := h.export(ExportOptions{})
	require.NoError(t, err)
	require.Empty(t, readFile(t, h.cfg.PatchFilePath()))
	require.Contains(t, stderr, "2 matched by .bubbleignore")
}

func TestExportRefusesACaseOnlyRename(t *testing.T) {
	h := basicHarness(t)
	if !caseInsensitive(t, h.sandbox) {
		t.Skip("needs a case-insensitive file system to stage the rename")
	}
	require.NoError(t, os.Rename(filepath.Join(h.sandbox, "src/a.go"), filepath.Join(h.sandbox, "src/A.go")))
	_, _, err := h.export(ExportOptions{})
	require.ErrorContains(t, err, "two names that are the same file on the Mac")
}

func TestExportReadsAgainWhenTheTreeMoves(t *testing.T) {
	h := basicHarness(t)
	h.write(h.sandbox, "src/a.go", "package changed\n")
	h.write(h.sandbox, "src/b.go", "package also\n")
	lists := h.count(listScript)
	moved := false
	h.beforeRead = func(script string, _ int) {
		if script == pullScript && !moved {
			moved = true
			require.NoError(t, os.Remove(filepath.Join(h.sandbox, "src/b.go")))
		}
	}
	patch := h.patch(ExportOptions{})
	require.Contains(t, patch, "+package changed")
	require.Contains(t, patch, "deleted file mode 100644", "the second read sees the file gone")
	require.Equal(t, lists+2, h.count(listScript))
}

func TestExportStopsWhenTheTreeKeepsMoving(t *testing.T) {
	h := basicHarness(t)
	h.write(h.sandbox, "src/a.go", "package changed\n")
	h.tarExit = 1
	lists := h.count(listScript)
	_, _, err := h.export(ExportOptions{})
	require.ErrorContains(t, err, "kept changing while bubble read them, twice in a row")
	require.Equal(t, lists+2, h.count(listScript))
	require.NoFileExists(t, h.cfg.PatchFilePath())
}

func TestExportNotesThatTheHostMovedSinceTheCopy(t *testing.T) {
	h := basicHarness(t)
	h.write(h.host, "other.txt", "o\n")
	h.commitAll()
	h.write(h.sandbox, "src/a.go", "package changed\n")
	_, stderr, err := h.export(ExportOptions{})
	require.NoError(t, err)
	require.Contains(t, stderr, "the host moved from commit")
}

func TestExportOfSeveralRepos(t *testing.T) {
	h := basicHarness(t)
	apiHost, apiSandbox := h.addRepo("api")
	h.write(apiHost, "main.go", "package main\n")
	runGit(t, apiHost, "add", "-A")
	runGit(t, apiHost, "commit", "-q", "-m", "c")
	h.copyInto(apiHost, apiSandbox, copyRecordKey("api"), h.vmPath("api"))

	h.write(apiSandbox, "main.go", "package main\n\nfunc main() {}\n")
	h.write(h.sandbox, "src/a.go", "package changed\n")
	info, _, err := h.export(ExportOptions{})
	require.NoError(t, err)
	require.Contains(t, readFile(t, h.cfg.RepoPatchFilePath(h.cfg.MainRepo)), "+package changed")
	require.Contains(t, readFile(t, h.cfg.RepoPatchFilePath("api")), "+func main() {}")
	require.Contains(t, info, "api")

	_, _, err = h.export(ExportOptions{Repo: "api", Apply: true})
	require.NoError(t, err)
	require.Contains(t, readFile(t, filepath.Join(apiHost, "main.go")), "func main() {}")
	require.Equal(t, "package a\n", readFile(t, filepath.Join(h.host, "src/a.go")), "--repo applies only that repo")
}

func TestExportOfARepoWithoutARecordNamesIt(t *testing.T) {
	h := basicHarness(t)
	h.addRepo("api")
	_, _, err := h.export(ExportOptions{})
	require.ErrorContains(t, err, "no record of what was copied")
}

func TestRemovingARepoChecksItForUnexportedChanges(t *testing.T) {
	h := basicHarness(t)
	apiHost, apiSandbox := h.addRepo("api")
	h.write(apiHost, "main.go", "package main\n")
	runGit(t, apiHost, "add", "-A")
	runGit(t, apiHost, "commit", "-q", "-m", "c")
	h.copyInto(apiHost, apiSandbox, copyRecordKey("api"), h.vmPath("api"))
	repo := h.cfg.AddedRepos[0]
	check := func() error {
		return refuseUnexportedRepoChanges(h.cfg.Name, h.cfg, repo, "refused", "export it first")
	}
	require.NoError(t, check(), "an untouched copy is safe to remove")

	h.write(apiSandbox, "main.go", "package changed\n")
	err := check()
	require.ErrorContains(t, err, "refused (")
	require.ErrorContains(t, err, "export it first")

	h.write(apiHost, "main.go", "package changed\n")
	require.NoError(t, check(), "changes already on the host are not lost")

	require.NoError(t, os.RemoveAll(copyRecordDir(h.cfg, copyRecordKey("api"))))
	err = check()
	require.ErrorContains(t, err, "could not check it for changes")
	require.True(t, strings.HasSuffix(err.Error(), "export it first"))
}

func TestShellWarnsWhenASandboxHasNoCopyRecord(t *testing.T) {
	h := basicHarness(t)
	var w strings.Builder
	defaultWarnMissingCopyRecords(&w, h.cfg)
	require.Empty(t, w.String())

	h.addRepo("api")
	h.cfg.AddedRepos = append(h.cfg.AddedRepos, config.Repo{Name: "docs", Path: t.TempDir()})
	defaultWarnMissingCopyRecords(&w, h.cfg)
	require.Contains(t, w.String(), `for repo api, so`)
	require.NotContains(t, w.String(), "docs", "a read-only repo is never exported")

	w.Reset()
	require.NoError(t, os.RemoveAll(copyRecordDir(h.cfg, "main")))
	defaultWarnMissingCopyRecords(&w, h.cfg)
	require.Contains(t, w.String(), "for the project, repo api")
	require.Contains(t, w.String(), "export it with the bubble version you used before")
}

func TestExportReportsATarFailureAfterEveryFileCameThrough(t *testing.T) {
	h := basicHarness(t)
	h.write(h.sandbox, "src/a.go", "package changed\n")
	h.tarExit = 2
	lists := h.count(listScript)
	_, _, err := h.export(ExportOptions{})
	require.ErrorContains(t, err, "tar did not finish cleanly")
	require.NotContains(t, err.Error(), "kept changing")
	require.Equal(t, lists+1, h.count(listScript), "a tar failure is not retried as movement")
}

func TestExportAppliesAPathTurnedBetweenFileAndFolder(t *testing.T) {
	h := basicHarness(t)
	require.NoError(t, os.Remove(filepath.Join(h.sandbox, "README.md")))
	h.write(h.sandbox, "README.md/x.txt", "x\n")
	require.NoError(t, os.RemoveAll(filepath.Join(h.sandbox, "src")))
	h.write(h.sandbox, "src", "now a file\n")
	_, stderr, err := h.export(ExportOptions{Apply: true})
	require.NoError(t, err, stderr)
	require.Equal(t, "x\n", readFile(t, filepath.Join(h.host, "README.md/x.txt")))
	require.Equal(t, "now a file\n", readFile(t, filepath.Join(h.host, "src")))
}

func TestApplyToSeveralReposChecksThemAllFirst(t *testing.T) {
	h := basicHarness(t)
	apiHost, apiSandbox := h.addRepo("api")
	h.write(apiHost, "main.go", "package main\n")
	runGit(t, apiHost, "add", "-A")
	runGit(t, apiHost, "commit", "-q", "-m", "c")
	h.copyInto(apiHost, apiSandbox, copyRecordKey("api"), h.vmPath("api"))
	mainTree, apiTree := recordTree(t, h, "main"), recordTree(t, h, copyRecordKey("api"))
	h.write(apiSandbox, "main.go", "package changed\n")
	h.write(h.sandbox, "src/a.go", "package changed\n")

	h.write(apiHost, "main.go", "package host\n")
	_, _, err := h.export(ExportOptions{Apply: true})
	require.ErrorContains(t, err, "no host repo was changed")
	require.ErrorContains(t, err, "repo api: ")
	require.Equal(t, "package a\n", readFile(t, filepath.Join(h.host, "src/a.go")), "one repo that cannot take its patch holds back the others")
	h.write(apiHost, "main.go", "package main\n")

	inner := runHostGitApply
	runHostGitApply = func(dir string, patch []byte, args ...string) ([]byte, error) {
		if dir == apiHost && !slices.Contains(args, "--check") {
			return []byte("error: simulated failure"), errors.New("exit status 1")
		}
		return inner(dir, patch, args...)
	}
	_, _, err = h.export(ExportOptions{Apply: true})
	runHostGitApply = inner
	require.ErrorContains(t, err, "Applied before it: "+h.cfg.MainRepo+"; not applied: none")
	require.ErrorContains(t, err, "bubble export --repo api --pending=dropped")
	require.Equal(t, "package changed\n", readFile(t, filepath.Join(h.host, "src/a.go")))
	require.NotEqual(t, mainTree, recordTree(t, h, "main"))
	require.Equal(t, apiTree, recordTree(t, h, copyRecordKey("api")))

	_, _, err = h.export(ExportOptions{Repo: "api", Pending: PendingDropped})
	require.NoError(t, err)
	_, _, err = h.export(ExportOptions{Apply: true})
	require.NoError(t, err)
	require.Equal(t, "package changed\n", readFile(t, filepath.Join(apiHost, "main.go")))
}

func TestExportOfSeveralReposRefusesWhatItCannotDo(t *testing.T) {
	h := basicHarness(t)
	h.addRepo("api")
	h.cfg.AddedRepos = append(h.cfg.AddedRepos, config.Repo{Name: "docs", Path: t.TempDir()})
	for _, output := range []string{"-", filepath.Join(t.TempDir(), "x.patch")} {
		_, _, err := h.export(ExportOptions{Output: output})
		require.ErrorContains(t, err, "need --repo <name>")
	}
	_, _, err := h.export(ExportOptions{Repo: "docs"})
	require.ErrorContains(t, err, "read-only")
	_, _, err = h.export(ExportOptions{Repo: "nope"})
	require.ErrorContains(t, err, `no repo named "nope"`)
}

func TestAnApplyWithNothingToApplyClearsTheOldPatchAndSavesTheListing(t *testing.T) {
	h := basicHarness(t)
	h.write(h.sandbox, "src/a.go", "package changed\n")
	h.patch(ExportOptions{})
	h.write(h.sandbox, "src/a.go", "package a\n")
	listing := filepath.Join(copyRecordDir(h.cfg, "main"), "listing")
	require.NoError(t, os.Remove(listing))
	info, _, err := h.export(ExportOptions{Apply: true})
	require.NoError(t, err)
	require.Contains(t, info, "nothing was applied")
	require.Empty(t, readFile(t, h.cfg.PatchFilePath()))
	require.FileExists(t, listing)
}
