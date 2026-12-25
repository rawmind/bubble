package vm

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

func readFile(t *testing.T, p string) string {
	t.Helper()
	data, err := os.ReadFile(p)
	require.NoError(t, err)
	return string(data)
}

func basicHarness(t *testing.T) *exportHarness {
	t.Helper()
	h := newExportHarness(t)
	h.write(h.host, "README.md", "hello\n")
	h.write(h.host, "src/a.go", "package a\n")
	h.write(h.host, "src/b.go", "package b\n")
	h.commitAll()
	h.copyIn()
	return h
}

func TestExportOfAnUntouchedSandboxIsEmpty(t *testing.T) {
	h := basicHarness(t)
	info, _, err := h.export(ExportOptions{})
	require.NoError(t, err)
	require.Contains(t, info, "no changes")
	require.Empty(t, readFile(t, h.cfg.PatchFilePath()))
	require.Empty(t, h.pulled, "with a saved listing, nothing unchanged is read from the sandbox")
}

func TestExportBuildsAPatchThatAppliesOnTheHost(t *testing.T) {
	h := basicHarness(t)
	h.write(h.sandbox, "src/a.go", "package a\n\nfunc A() {}\n")
	require.NoError(t, os.Remove(filepath.Join(h.sandbox, "src/b.go")))
	h.write(h.sandbox, "docs/new.md", "# new\n")
	info, _, err := h.export(ExportOptions{})
	require.NoError(t, err)
	require.Contains(t, info, "3 files changed")
	patch := readFile(t, h.cfg.PatchFilePath())
	require.Contains(t, patch, "+func A() {}")
	require.Contains(t, patch, "deleted file mode 100644")
	require.Contains(t, patch, "new file mode 100644")
	require.Equal(t, [][]string{{"./src/a.go"}, {"./docs/new.md"}}, h.pulled, "only the changed file and the new file are read")
	runGit(t, h.host, "apply", "--check", h.cfg.PatchFilePath())
}

func TestExportWithoutASavedListingComparesEveryFile(t *testing.T) {
	h := basicHarness(t)
	require.NoError(t, os.Remove(filepath.Join(copyRecordDir(h.cfg, "main"), "listing")))
	h.write(h.sandbox, "src/a.go", "package a2\n")
	patch := h.patch(ExportOptions{})
	require.Contains(t, patch, "+package a2")
	require.NotContains(t, patch, "README.md", "a file read again but unchanged is not in the patch")
	require.Len(t, h.pulled[0], 3, "without hints every copied file is read")
}

func TestExportNoticesAnEditThatKeepsSizeAndTime(t *testing.T) {
	h := basicHarness(t)
	p := filepath.Join(h.sandbox, "src/a.go")
	info, err := os.Stat(p)
	require.NoError(t, err)
	h.write(h.sandbox, "src/a.go", "package z\n")
	require.NoError(t, os.Chtimes(p, info.ModTime(), info.ModTime()))
	require.Contains(t, h.patch(ExportOptions{}), "+package z", "the change time still shows the edit")
}

func TestExportWithoutARecordSaysWhatResetCosts(t *testing.T) {
	h := newExportHarness(t)
	h.write(h.host, "a", "1")
	h.commitAll()
	_, _, err := h.export(ExportOptions{})
	require.ErrorContains(t, err, "no record of what was copied")
	require.ErrorContains(t, err, "discards every change in the sandbox")
	require.NoFileExists(t, h.cfg.PatchFilePath())
}

func TestExportNeverReadsTheAgentsGitData(t *testing.T) {
	h := basicHarness(t)
	h.write(h.sandbox, "src/a.go", "package changed\n")
	require.NoError(t, os.RemoveAll(filepath.Join(h.sandbox, ".git")))
	h.write(h.sandbox, ".git/config", "[core]\n\tfsmonitor = touch /tmp/pwned\n")
	h.write(h.sandbox, ".git/index", "garbage")
	patch := h.patch(ExportOptions{})
	require.Contains(t, patch, "+package changed")
	require.NotContains(t, patch, ".git/")
	for _, s := range h.scripts {
		require.NotRegexp(t, `(^|[\s;&|(])git\s`, s, "no git runs in the VM")
	}
}

func TestExportDryRunWritesNothing(t *testing.T) {
	h := basicHarness(t)
	h.write(h.sandbox, "src/a.go", "package changed\n")
	h.write(h.sandbox, "new.txt", "n\n")
	before := recordTree(t, h, "main")
	require.NoError(t, os.RemoveAll(h.cfg.OutputDir()))
	info, _, err := h.export(ExportOptions{DryRun: true})
	require.NoError(t, err)
	require.Contains(t, info, "src/a.go")
	require.Contains(t, info, `new files: "new.txt"`)
	require.NoDirExists(t, h.cfg.OutputDir())
	require.Empty(t, h.applyCalls)
	require.Equal(t, before, recordTree(t, h, "main"), "a dry run never moves the record")
}

func TestExportToAPathOrStdout(t *testing.T) {
	h := basicHarness(t)
	h.write(h.sandbox, "src/a.go", "package changed\n")
	require.NoError(t, os.MkdirAll(h.cfg.OutputDir(), 0o700))
	require.NoError(t, os.WriteFile(h.cfg.PatchFilePath(), []byte("stale"), 0o600))
	target := filepath.Join(t.TempDir(), "chosen.patch")
	_, _, err := h.export(ExportOptions{Output: target})
	require.NoError(t, err)
	require.Contains(t, readFile(t, target), "+package changed")
	require.NoFileExists(t, h.cfg.PatchFilePath(), "-o leaves no stale default patch")
	info, err := os.Stat(target)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(patchFilePerm), info.Mode().Perm())

	var stdout, stderr string
	stdout, stderr = captureOutput(t, func() {
		err = ExportChanges(h.cfg.Name, h.cfg, h.host, ExportOptions{Output: "-"})
	})
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(stdout, "diff --git "), "stdout holds only the patch")
	require.NotContains(t, stdout, "bubble:")
	require.Contains(t, stderr, "patch streamed to stdout")
}

func TestExportRefusesASymlinkedOutputFolder(t *testing.T) {
	h := basicHarness(t)
	victim := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Dir(h.cfg.OutputDir()), 0o700))
	require.NoError(t, os.Symlink(victim, h.cfg.OutputDir()))
	_, _, err := h.export(ExportOptions{})
	require.ErrorContains(t, err, "not a plain directory")
	entries, _ := os.ReadDir(victim)
	require.Empty(t, entries)
}

func TestExportOptionsThatCannotBeCombined(t *testing.T) {
	h := basicHarness(t)
	for _, opts := range []ExportOptions{
		{Merge: true},
		{Merge: true, Apply: true},
		{AllowDelete: true},
		{Pending: "maybe"},
		{Pending: PendingApplied, Apply: true},
		{Pending: PendingDropped, Output: "x"},
	} {
		_, _, err := h.export(opts)
		require.Error(t, err, "%+v", opts)
	}
	_, _, err := h.export(ExportOptions{Merge: true, Apply: true})
	require.ErrorContains(t, err, "not available in this version")
}

func TestExportLeavesOutWhatGitIgnores(t *testing.T) {
	h := newExportHarness(t)
	h.write(h.host, ".gitignore", "node_modules/\n*.log\n")
	h.write(h.host, "a.txt", "a\n")
	h.write(h.host, "node_modules/pkg/index.js", "x\n")
	h.write(h.host, ".git/info/exclude", ".handoff/\n")
	h.commitAll()
	h.write(h.host, ".handoff/TASK.md", "task\n")
	h.copyIn()
	h.write(h.sandbox, "node_modules/pkg/index.js", "changed\n")
	h.write(h.sandbox, "node_modules/new.js", "n\n")
	h.write(h.sandbox, "debug.log", "l\n")
	h.write(h.sandbox, ".handoff/TASK.md", "edited\n")
	h.write(h.sandbox, ".handoff/RESULT.md", "r\n")
	h.write(h.sandbox, "keep.txt", "k\n")
	_, stderr, err := h.export(ExportOptions{})
	require.NoError(t, err)
	patch := readFile(t, h.cfg.PatchFilePath())
	require.Contains(t, patch, "keep.txt")
	for _, gone := range []string{"node_modules", "debug.log", ".handoff"} {
		require.NotContains(t, patch, gone)
	}
	require.Contains(t, stderr, "ignored by git")
	require.NotContains(t, stderr, "warning", "a changed copied file that git still ignores is only counted")
}

func TestExportWarnsAboutACopiedIgnoredFileTheAgentUnignored(t *testing.T) {
	h := newExportHarness(t)
	h.write(h.host, ".gitignore", "build/\n")
	h.write(h.host, "build/out.txt", "o\n")
	h.commitAll()
	h.copyIn()
	h.write(h.sandbox, ".gitignore", "")
	h.write(h.sandbox, "build/out.txt", "changed\n")
	_, stderr, err := h.export(ExportOptions{})
	require.NoError(t, err)
	require.NotContains(t, readFile(t, h.cfg.PatchFilePath()), "build/out.txt", "the host has that file, so the patch must not add it")
	require.Contains(t, stderr, `"build/out.txt"`)
}

func TestExportDropsNestedReposAndSpecialFiles(t *testing.T) {
	h := basicHarness(t)
	h.write(h.sandbox, "vendor/lib/.git/HEAD", "ref\n")
	h.write(h.sandbox, "vendor/lib/x.go", "x\n")
	h.write(h.sandbox, "src/.git/HEAD", "ref\n")
	h.write(h.sandbox, "src/c.go", "package c\n")
	require.NoError(t, syscall.Mkfifo(filepath.Join(h.sandbox, "fifo"), 0o644))
	_, stderr, err := h.export(ExportOptions{})
	require.NoError(t, err)
	patch := readFile(t, h.cfg.PatchFilePath())
	require.NotContains(t, patch, "vendor/")
	require.NotContains(t, patch, "fifo")
	require.NotContains(t, patch, ".git")
	require.Contains(t, patch, "src/c.go", "files beside a nested .git inside a copied folder are exported")
	require.Contains(t, stderr, "nested repos")
	require.Contains(t, stderr, `"src"`)
	require.Contains(t, stderr, `"fifo"`)
}

func TestExportOfSymlinksAndModes(t *testing.T) {
	h := basicHarness(t)
	require.NoError(t, os.Symlink("../README.md", filepath.Join(h.sandbox, "src/link")))
	require.NoError(t, os.Chmod(filepath.Join(h.sandbox, "src/a.go"), 0o755))
	_, stderr, err := h.export(ExportOptions{})
	require.NoError(t, err)
	patch := readFile(t, h.cfg.PatchFilePath())
	require.Contains(t, patch, "new file mode 120000")
	require.Contains(t, patch, "+../README.md")
	require.Contains(t, patch, "new mode 100755")
	require.Contains(t, stderr, `"src/link" -> "../README.md"`)
}

func TestExportNoUntrackedListsWhatItLeavesOut(t *testing.T) {
	h := basicHarness(t)
	h.write(h.sandbox, "new.txt", "n\n")
	h.write(h.sandbox, "src/a.go", "package changed\n")
	_, stderr, err := h.export(ExportOptions{NoUntracked: true})
	require.NoError(t, err)
	patch := readFile(t, h.cfg.PatchFilePath())
	require.NotContains(t, patch, "new.txt")
	require.Contains(t, patch, "package changed")
	require.Contains(t, stderr, `"new.txt"`)
}

func TestExportKeepsFilesTheChangedBubbleignoreHides(t *testing.T) {
	h := basicHarness(t)
	h.write(h.host, ".bubbleignore", "src/b.go\nnewly/\n")
	h.write(h.sandbox, "src/b.go", "package agent\n")
	h.write(h.sandbox, "src/a.go", "package changed\n")
	h.write(h.sandbox, "newly/x", "x\n")
	_, stderr, err := h.export(ExportOptions{})
	require.NoError(t, err)
	patch := readFile(t, h.cfg.PatchFilePath())
	require.NotContains(t, patch, "src/b.go", "a file the user hid after the copy is neither changed nor deleted")
	require.NotContains(t, patch, "newly/")
	require.Contains(t, patch, "package changed")
	require.Contains(t, stderr, ".bubbleignore changed since the copy")
	require.Contains(t, stderr, `"src/b.go"`)
	require.Contains(t, stderr, "discards whatever the sandbox has")
	require.Contains(t, stderr, "`bubble run --sync`")
	require.NotContains(t, stderr, "bubble shell --sync", "only run takes --sync")
}

func TestExportStopsAtTheFileSizeLimit(t *testing.T) {
	h := basicHarness(t)
	orig := maxPullFileBytes
	t.Cleanup(func() { maxPullFileBytes = orig })
	maxPullFileBytes = 4
	h.write(h.sandbox, "big.bin", "123456789")
	_, _, err := h.export(ExportOptions{})
	require.ErrorContains(t, err, `"big.bin"`)
	require.ErrorContains(t, err, "nothing was written")
	require.NoFileExists(t, h.cfg.PatchFilePath())
}

func TestExportStopsAtTheTotalLimit(t *testing.T) {
	h := basicHarness(t)
	orig := maxPullTotalBytes
	t.Cleanup(func() { maxPullTotalBytes = orig })
	maxPullTotalBytes = 10
	h.write(h.sandbox, "a.bin", "123456")
	h.write(h.sandbox, "b.bin", "123456")
	_, _, err := h.export(ExportOptions{})
	require.ErrorContains(t, err, "add up to more than")
}
