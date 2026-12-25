package vm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func (h *exportHarness) applyByHand() {
	h.t.Helper()
	runGit(h.t, h.host, "apply", h.cfg.PatchFilePath())
}

func (h *exportHarness) pendingApplied() (string, string) {
	h.t.Helper()
	info, stderr, err := h.export(ExportOptions{Pending: PendingApplied})
	require.NoError(h.t, err)
	return info, stderr
}

func (h *exportHarness) requireNoChanges() {
	h.t.Helper()
	info, _, err := h.export(ExportOptions{})
	require.NoError(h.t, err)
	require.Contains(h.t, info, "no changes")
}

func TestAPatchAppliedByHandIsRecorded(t *testing.T) {
	h := newExportHarness(t)
	h.write(h.host, ".bubbleignore", "secret/\n")
	h.write(h.host, "a.txt", "a\n")
	h.write(h.host, "b.txt", "b\n")
	h.commitAll()
	h.copyIn()
	h.write(h.sandbox, ".bubbleignore", "secret/\nmore/\n")
	h.write(h.sandbox, "new.txt", "n\n")
	require.NoError(t, os.Remove(filepath.Join(h.sandbox, "b.txt")))
	h.patch(ExportOptions{})
	_, _, err := h.export(ExportOptions{Apply: true})
	require.ErrorContains(t, err, "bubble export --pending=applied")
	h.applyByHand()

	h.write(h.sandbox, "a.txt", "later\n")
	h.write(h.sandbox, "later.txt", "l\n")
	info, _ := h.pendingApplied()
	require.Contains(t, info, "recorded 3 change(s)")
	require.Equal(t, "a\n", readFile(t, filepath.Join(h.host, "a.txt")), "recording never changes the host")

	info, _, err = h.export(ExportOptions{Apply: true})
	require.NoError(t, err)
	require.Contains(t, info, "2 files changed")
	require.Equal(t, "later\n", readFile(t, filepath.Join(h.host, "a.txt")))
	require.Equal(t, "l\n", readFile(t, filepath.Join(h.host, "later.txt")))
	h.pulled = nil
	h.requireNoChanges()
	require.Empty(t, h.pulled)
}

func TestPendingAppliedRecordsNothingTheHostDoesNotHold(t *testing.T) {
	h := basicHarness(t)
	h.write(h.sandbox, "src/a.go", "package changed\n")
	before := recordTree(t, h, "main")
	info, _ := h.pendingApplied()
	require.Contains(t, info, "wrote no patch")
	h.patch(ExportOptions{})
	info, _ = h.pendingApplied()
	require.Contains(t, info, "nothing was recorded")
	require.Equal(t, before, recordTree(t, h, "main"))
	require.Contains(t, h.patch(ExportOptions{}), "+package changed")
}

func TestPendingAppliedWithoutAListingKeepsTheOtherChanges(t *testing.T) {
	h := basicHarness(t)
	require.NoError(t, os.Remove(filepath.Join(copyRecordDir(h.cfg, "main"), "listing")))
	h.write(h.sandbox, "src/a.go", "package both\n")
	h.write(h.sandbox, "src/b.go", "package sandbox\n")
	h.patch(ExportOptions{})
	h.write(h.host, "src/a.go", "package both\n")
	info, _ := h.pendingApplied()
	require.Contains(t, info, `stay in the next export: "src/b.go"`)
	patch := h.patch(ExportOptions{})
	require.Contains(t, patch, "+package sandbox")
	require.NotContains(t, patch, "package both")
}

func TestAFolderTurnedIntoAFileByHandIsRecorded(t *testing.T) {
	h := basicHarness(t)
	require.NoError(t, os.RemoveAll(filepath.Join(h.sandbox, "src")))
	h.write(h.sandbox, "src", "now a file\n")
	h.patch(ExportOptions{})
	h.applyByHand()
	_, _, err := h.export(ExportOptions{})
	require.ErrorContains(t, err, "--pending=applied")
	h.pendingApplied()
	h.requireNoChanges()
}

func TestAHandAppliedFileWithOtherLineEndingsIsRecorded(t *testing.T) {
	h := newExportHarness(t)
	h.write(h.host, ".gitattributes", "*.txt text eol=crlf\n")
	h.write(h.host, "a.txt", "a\r\n")
	h.commitAll()
	h.copyIn()
	h.write(h.sandbox, "new.txt", "n\n")
	h.patch(ExportOptions{})
	h.applyByHand()
	require.Equal(t, "n\r\n", readFile(t, filepath.Join(h.host, "new.txt")))
	h.pendingApplied()
	h.requireNoChanges()
}

func TestFilesEditedAfterAHandApplyAreNamedAndStayInTheNextExport(t *testing.T) {
	h := basicHarness(t)
	h.write(h.sandbox, "new.txt", "n\n")
	h.write(h.sandbox, "src/a.go", "package changed\n")
	h.patch(ExportOptions{})
	h.applyByHand()
	h.write(h.host, "new.txt", "n\nmore by the user\n")
	info, _ := h.pendingApplied()
	require.Contains(t, info, "recorded 1 change(s)")
	require.Contains(t, info, `may not apply to them: "new.txt". Move your version aside`)
	_, _, err := h.export(ExportOptions{Apply: true})
	require.ErrorContains(t, err, "move that aside")
	require.Equal(t, "n\nmore by the user\n", readFile(t, filepath.Join(h.host, "new.txt")))
	require.NoError(t, os.Rename(filepath.Join(h.host, "new.txt"), filepath.Join(h.host, "..", "mine.txt")))
	_, _, err = h.export(ExportOptions{Apply: true})
	require.NoError(t, err)
	require.Equal(t, "n\n", readFile(t, filepath.Join(h.host, "new.txt")))
	h.requireNoChanges()
}

func TestAnOlderPatchAppliedByHandDoesNotHideLaterWork(t *testing.T) {
	h := basicHarness(t)
	h.write(h.sandbox, "new.txt", "first\n")
	older := h.patch(ExportOptions{})
	h.write(h.sandbox, "new.txt", "second\n")
	h.write(h.sandbox, "src/a.go", "package second\n")
	h.patch(ExportOptions{})
	saved := filepath.Join(t.TempDir(), "older.patch")
	require.NoError(t, os.WriteFile(saved, []byte(older), 0o600))
	runGit(t, h.host, "apply", saved)
	before := recordTree(t, h, "main")
	info, _ := h.pendingApplied()
	require.Contains(t, info, `"new.txt". Move your version aside`)
	require.Equal(t, before, recordTree(t, h, "main"))
	require.NoError(t, os.Remove(filepath.Join(h.host, "new.txt")))
	patch := h.patch(ExportOptions{})
	require.Contains(t, patch, "+second")
	require.Contains(t, patch, "+package second")
}

func TestTheRestOfAnOlderPatchDoesNotHideLaterWork(t *testing.T) {
	h := basicHarness(t)
	h.write(h.sandbox, "new.txt", "first\n")
	h.write(h.sandbox, "src/a.go", "package first\n")
	h.patch(ExportOptions{})
	h.write(h.host, "src/a.go", "package first\n")
	h.pendingApplied()
	h.write(h.sandbox, "new.txt", "second\n")
	h.patch(ExportOptions{})
	h.write(h.host, "new.txt", "first\n")
	before := recordTree(t, h, "main")
	h.pendingApplied()
	require.Equal(t, before, recordTree(t, h, "main"))
}

func TestAnOlderPatchThatHoldsMoreIsNotTakenForTheLastOne(t *testing.T) {
	lines := func(first, last string) string {
		return first + strings.Repeat("same\n", 20) + last
	}
	h := newExportHarness(t)
	h.write(h.host, "f.txt", lines("", "last\n"))
	h.commitAll()
	h.copyIn()
	h.write(h.sandbox, "f.txt", lines("first\n", ""))
	h.patch(ExportOptions{})
	h.write(h.sandbox, "f.txt", lines("first\n", "last\n"))
	h.patch(ExportOptions{})
	h.write(h.host, "f.txt", lines("first\n", ""))
	before := recordTree(t, h, "main")
	info, _ := h.pendingApplied()
	require.Contains(t, info, `"f.txt". Move your version aside`)
	require.Equal(t, before, recordTree(t, h, "main"))
}

func TestTheAgentMayWorkOnAfterAPatchWasAppliedByHand(t *testing.T) {
	h := basicHarness(t)
	h.write(h.sandbox, "src/a.go", "package one\n")
	h.patch(ExportOptions{})
	h.applyByHand()
	h.write(h.sandbox, "src/a.go", "package two\n")
	_, stderr, err := h.export(ExportOptions{})
	require.NoError(t, err)
	require.Contains(t, stderr, "already holds changes of an earlier patch")
	_, _, err = h.export(ExportOptions{Apply: true})
	require.ErrorContains(t, err, "already holds the last patch")
	h.pendingApplied()
	_, _, err = h.export(ExportOptions{Apply: true})
	require.NoError(t, err)
	require.Equal(t, "package two\n", readFile(t, filepath.Join(h.host, "src/a.go")))
	h.requireNoChanges()
}

func TestARefusedApplyPointsToAPartlyAppliedPatch(t *testing.T) {
	h := basicHarness(t)
	h.write(h.sandbox, "src/a.go", "package one\n")
	h.write(h.sandbox, "src/b.go", "package one\n")
	h.patch(ExportOptions{})
	h.write(h.host, "src/a.go", "package one\n")
	_, _, err := h.export(ExportOptions{Apply: true})
	require.ErrorContains(t, err, "no host repo was changed")
	require.ErrorContains(t, err, "--pending=applied")
	h.pendingApplied()
	_, _, err = h.export(ExportOptions{Apply: true})
	require.NoError(t, err)
	h.requireNoChanges()
}

func TestPendingAppliedSettlesEveryRepo(t *testing.T) {
	h := basicHarness(t)
	apiHost, apiSandbox := h.addRepo("api")
	h.write(apiHost, "main.go", "package main\n")
	runGit(t, apiHost, "add", "-A")
	runGit(t, apiHost, "commit", "-q", "-m", "c")
	h.copyInto(apiHost, apiSandbox, copyRecordKey("api"), h.vmPath("api"))
	h.write(h.sandbox, "src/a.go", "package changed\n")
	h.write(apiSandbox, "main.go", "package changed\n")
	_, _, err := h.export(ExportOptions{})
	require.NoError(t, err)
	h.failApply = true
	_, _, err = h.export(ExportOptions{Repo: "api", Apply: true})
	require.ErrorContains(t, err, "failed part way")
	h.failApply = false
	h.write(apiHost, "main.go", "package changed\n")
	h.write(h.host, "src/a.go", "package changed\n")
	info, _ := h.pendingApplied()
	require.Contains(t, info, "marked as applied")
	require.Contains(t, info, "recorded 1 change(s)")
	h.requireNoChanges()
}

func TestPendingAppliedRefusesAnApplyTheHostDoesNotHold(t *testing.T) {
	h := basicHarness(t)
	h.write(h.sandbox, "src/a.go", "package sandbox\n")
	before := recordTree(t, h, "main")
	h.failApply = true
	_, _, err := h.export(ExportOptions{Apply: true})
	require.Error(t, err)
	h.failApply = false
	_, _, err = h.export(ExportOptions{Pending: PendingApplied})
	require.ErrorContains(t, err, `"src/a.go"`)
	require.Equal(t, before, recordTree(t, h, "main"))
	_, _, err = h.export(ExportOptions{Pending: PendingDropped})
	require.NoError(t, err)
	require.Contains(t, h.patch(ExportOptions{}), "+package sandbox")
}

func TestARepoThatCannotBeSettledDoesNotStopTheOthers(t *testing.T) {
	h := basicHarness(t)
	apiHost, apiSandbox := h.addRepo("api")
	h.write(apiHost, "main.go", "package main\n")
	runGit(t, apiHost, "add", "-A")
	runGit(t, apiHost, "commit", "-q", "-m", "c")
	h.copyInto(apiHost, apiSandbox, copyRecordKey("api"), h.vmPath("api"))
	h.write(apiSandbox, "main.go", "package changed\n")
	h.write(h.sandbox, "src/a.go", "package changed\n")
	h.failApply = true
	_, _, err := h.export(ExportOptions{Apply: true})
	require.ErrorContains(t, err, "failed part way")
	h.failApply = false
	h.write(apiHost, "main.go", "package changed\n")
	info, _, err := h.export(ExportOptions{Pending: PendingApplied})
	require.ErrorContains(t, err, `"src/a.go"`)
	require.Contains(t, info, "recorded 1 change(s)")
}

func TestTheDeletionAdviceKeepsTheRepo(t *testing.T) {
	h := basicHarness(t)
	apiHost, apiSandbox := h.addRepo("api")
	h.write(apiHost, "main.go", "package main\n")
	runGit(t, apiHost, "add", "-A")
	runGit(t, apiHost, "commit", "-q", "-m", "c")
	h.write(apiHost, "notes.txt", "only here\n")
	h.copyInto(apiHost, apiSandbox, copyRecordKey("api"), h.vmPath("api"))
	require.NoError(t, os.Remove(filepath.Join(apiSandbox, "notes.txt")))
	_, _, err := h.export(ExportOptions{Repo: "api", Apply: true})
	require.ErrorContains(t, err, "bubble export --repo api --apply --allow-delete")
}
