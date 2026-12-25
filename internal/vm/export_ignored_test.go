package vm

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExportLeavesOutNewFilesInAFolderThatIgnoresItself(t *testing.T) {
	h := newExportHarness(t)
	h.write(h.host, "a.txt", "a\n")
	h.commitAll()
	h.write(h.host, "venv/.gitignore", "*\n")
	h.write(h.host, "venv/lib/x.py", "x\n")
	h.copyIn()
	h.write(h.sandbox, "a.txt", "b\n")
	h.write(h.sandbox, "venv/lib/new.py", "n\n")
	h.write(h.sandbox, "venv/lib/x.py", "changed\n")
	_, stderr, err := h.export(ExportOptions{})
	require.NoError(t, err)
	require.Contains(t, stderr, "2 ignored by git")
	patch := readFile(t, h.cfg.PatchFilePath())
	require.Contains(t, patch, "a.txt")
	require.NotContains(t, patch, "venv")
}

func TestExportFollowsATopGitignoreThatIgnoresItself(t *testing.T) {
	h := newExportHarness(t)
	h.write(h.host, "a.txt", "a\n")
	h.commitAll()
	h.write(h.host, ".gitignore", ".gitignore\n*.log\n")
	h.copyIn()
	h.write(h.sandbox, "new.log", "n\n")
	h.write(h.sandbox, "new.txt", "n\n")
	patch := h.patch(ExportOptions{})
	require.Contains(t, patch, "new.txt")
	require.NotContains(t, patch, "new.log")
}

func TestAHostIgnoredFileStaysOutAfterAnApplyWithoutAListing(t *testing.T) {
	h := newExportHarness(t)
	h.write(h.host, "a.txt", "a\n")
	h.write(h.host, ".gitignore", ".env\n")
	h.commitAll()
	h.write(h.host, ".env", "SECRET=1\n")
	h.copyIn()
	require.NoError(t, os.Remove(filepath.Join(copyRecordDir(h.cfg, "main"), "listing")))
	h.write(h.sandbox, ".gitignore", "other\n")
	_, stderr, err := h.export(ExportOptions{Apply: true})
	require.NoError(t, err)
	require.Contains(t, stderr, `".env"`)
	h.write(h.sandbox, "a.txt", "b\n")
	patch := h.patch(ExportOptions{})
	require.Contains(t, patch, "a.txt")
	require.NotContains(t, patch, "SECRET")
}

func hostWithIgnoredSecret(t *testing.T) *exportHarness {
	t.Helper()
	h := newExportHarness(t)
	h.write(h.host, "a.txt", "a\n")
	h.write(h.host, ".gitignore", ".env\nnode_modules/\n")
	h.commitAll()
	h.write(h.host, ".env", "SECRET=1\n")
	return h
}

func TestAHostIgnoredFileStaysOutWhenALinkBecomesAFolder(t *testing.T) {
	h := hostWithIgnoredSecret(t)
	h.write(h.host, "real/x.txt", "x\n")
	require.NoError(t, os.Symlink("real", filepath.Join(h.host, "link")))
	h.commitAll()
	h.copyIn()
	require.NoError(t, os.Remove(filepath.Join(copyRecordDir(h.cfg, "main"), "listing")))
	h.write(h.sandbox, ".gitignore", "other\n")
	require.NoError(t, os.Remove(filepath.Join(h.sandbox, "link")))
	h.write(h.sandbox, "link/x.txt", "x\n")
	_, stderr, err := h.export(ExportOptions{})
	require.NoError(t, err)
	require.Contains(t, stderr, `".env"`)
	patch := readFile(t, h.cfg.PatchFilePath())
	require.Contains(t, patch, "link/x.txt")
	require.NotContains(t, patch, "SECRET")
}

func TestExportStopsWhenGitCannotSayWhatTheHostIgnores(t *testing.T) {
	h := hostWithIgnoredSecret(t)
	h.copyIn()
	require.NoError(t, os.Remove(filepath.Join(copyRecordDir(h.cfg, "main"), "listing")))
	h.write(h.sandbox, ".gitignore", "other\n")
	require.NoError(t, os.WriteFile(filepath.Join(h.host, ".git", "config"), []byte("[broken\n"), 0o644))
	_, _, err := h.export(ExportOptions{})
	require.ErrorContains(t, err, "could not ask git which files the host ignores")
	require.NoFileExists(t, h.cfg.PatchFilePath())
}

func TestAHostIgnoredFileStaysOutAfterAnApplyOfCopiedFilesOnly(t *testing.T) {
	h := hostWithIgnoredSecret(t)
	h.copyIn()
	require.NoError(t, os.Remove(filepath.Join(copyRecordDir(h.cfg, "main"), "listing")))
	h.write(h.sandbox, "a.txt", "b\n")
	_, stderr, err := h.export(ExportOptions{Apply: true, NoUntracked: true})
	require.NoError(t, err, stderr)
	h.write(h.sandbox, ".gitignore", "other\n")
	require.NotContains(t, h.patch(ExportOptions{}), "SECRET")
}

func TestExportReadsAgainWhenAFolderIsSwappedDuringTheRead(t *testing.T) {
	h := hostWithIgnoredSecret(t)
	h.write(h.host, "src/app/main.go", "package main\n")
	h.commitAll()
	h.copyIn()
	h.write(h.sandbox, "src/app/main.go", "package main // edit\n")
	h.write(h.sandbox, "node_modules/evil/main.go", "package main // evil\n")
	app, aside := filepath.Join(h.sandbox, "src/app"), filepath.Join(h.sandbox, "src/aside")
	h.beforeRead = func(script string, _ int) {
		switch script {
		case pullScript:
			if h.count(pullScript) == 1 {
				require.NoError(t, os.Rename(app, aside))
				require.NoError(t, os.Rename(filepath.Join(h.sandbox, "node_modules/evil"), app))
			}
		case parentsScript:
			if h.count(parentsScript) == 1 {
				require.NoError(t, os.Rename(app, filepath.Join(h.sandbox, "node_modules/evil")))
				require.NoError(t, os.Rename(aside, app))
			}
		}
	}
	patch := h.patch(ExportOptions{})
	require.Equal(t, 2, h.count(parentsScript))
	require.Contains(t, patch, "// edit")
	require.NotContains(t, patch, "evil")
}

func TestOddGitignoresInAnIgnoredFolderDoNotStopTheExport(t *testing.T) {
	h := hostWithIgnoredSecret(t)
	h.copyIn()
	h.write(h.sandbox, "a.txt", "b\n")
	h.write(h.sandbox, "node_modules/a/x", "x\n")
	require.NoError(t, os.Symlink("x", filepath.Join(h.sandbox, "node_modules/a/.gitignore")))
	h.write(h.sandbox, "node_modules/b/.gitignore", "x\n")
	require.NoError(t, os.Chmod(filepath.Join(h.sandbox, "node_modules/b/.gitignore"), 0))
	patch := h.patch(ExportOptions{})
	require.Contains(t, patch, "a.txt")
	require.NotContains(t, patch, "node_modules")

	h.write(h.sandbox, "src/new.txt", "n\n")
	h.write(h.sandbox, "src/.gitignore", "new.txt\n")
	require.NoError(t, os.Chmod(filepath.Join(h.sandbox, "src/.gitignore"), 0))
	_, _, err := h.export(ExportOptions{})
	require.ErrorContains(t, err, `"src/.gitignore"`)
}

func TestAnUntouchedSandboxWithASelfIgnoringTopGitignoreIsNotRead(t *testing.T) {
	h := newExportHarness(t)
	h.write(h.host, "a.txt", "a\n")
	h.commitAll()
	h.write(h.host, ".gitignore", ".gitignore\n")
	h.copyIn()
	h.patch(ExportOptions{})
	require.Empty(t, h.pulled)
}

func TestAFileOverAFolderWithANewlyHiddenFileIsExplained(t *testing.T) {
	h := newExportHarness(t)
	h.write(h.host, "conf/x.key", "k\n")
	h.commitAll()
	h.copyIn()
	h.write(h.host, ".bubbleignore", "*.key\n")
	require.NoError(t, os.RemoveAll(filepath.Join(h.sandbox, "conf")))
	h.write(h.sandbox, "conf", "now a file\n")
	_, _, err := h.export(ExportOptions{})
	require.ErrorContains(t, err, `Rename "conf" in the sandbox`)
}
