package vm

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
)

func restoreHostGitLookup(t *testing.T) {
	t.Helper()
	orig := lookupHostGit
	t.Cleanup(func() { lookupHostGit = orig })
}

type unpreparedWorkspace struct {
	exportHarness
	prepared bool
}

func (w *unpreparedWorkspace) Prepare() error {
	w.prepared = true
	return errors.New("no VM")
}

func TestExportWithoutHostGitStopsBeforeTheVM(t *testing.T) {
	restoreHostGitLookup(t)
	lookupHostGit = func(string) (string, error) { return "", errors.New("not found") }
	ws := &unpreparedWorkspace{}
	err := exportChanges(ws, config.Config{MainRepo: "proj"}, "/some/project", ExportOptions{})
	require.ErrorContains(t, err, "git not found on PATH")
	require.False(t, ws.prepared)
}

func TestCheckHostGitAvailable_NotFoundReturnsError(t *testing.T) {
	restoreHostGitLookup(t)

	lookupHostGit = func(file string) (string, error) {
		return "", errors.New("exec: \"git\": executable file not found in $PATH")
	}

	err := checkHostGitAvailable()
	require.Error(t, err)
	require.Contains(t, err.Error(), "git not found on PATH")
}

func TestCheckHostGitAvailable_FoundReturnsNil(t *testing.T) {
	restoreHostGitLookup(t)

	lookupHostGit = func(file string) (string, error) {
		return "/usr/bin/git", nil
	}

	require.NoError(t, checkHostGitAvailable())
}

func TestEnsureExportOutputDir_TightensOpenMode(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	cfg, err := config.New("bubble-exporttest-1111111111111111")
	require.NoError(t, err)

	require.NoError(t, os.MkdirAll(cfg.OutputDir(), 0o777), "precondition: export output dir exists with the old world-writable mode")
	require.NoError(t, os.Chmod(cfg.OutputDir(), 0o777), "precondition: export output dir exists with the old world-writable mode")

	require.NoError(t, ensureExportOutputDir(cfg))

	info, statErr := os.Stat(cfg.OutputDir())
	require.NoError(t, statErr)
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm(),
		"no container writes the output dir any more, so it must be private to the host user")
}

func TestEnsureExportOutputDir_CreatesMissingPerNameSubdir(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	cfg, err := config.New("bubble-exporttest-2222222222222222")
	require.NoError(t, err)

	_, statErr := os.Stat(cfg.OutputDir())
	require.True(t, os.IsNotExist(statErr), "precondition: per-name output subdir must not exist yet (shared-mode case)")

	require.NoError(t, ensureExportOutputDir(cfg))

	info, statErr := os.Stat(cfg.OutputDir())
	require.NoError(t, statErr)
	require.True(t, info.IsDir())
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm(),
		"the per-name output subdir must be created private to the host user")
}

func stdinApplyFixture(t *testing.T) (repo string, patch []byte) {
	t.Helper()
	skipIfNoGit(t)
	repo = t.TempDir()
	initGitRepo(t, repo)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.txt"), []byte("base\n"), 0o644))
	runGit(t, repo, "add", "a.txt")
	runGit(t, repo, "commit", "-q", "-m", "base")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.txt"), []byte("changed\n"), 0o644))
	patch = []byte(runGit(t, repo, "diff") + "\n")
	runGit(t, repo, "checkout", "--", "a.txt")
	return repo, patch
}

func TestRunHostGitApply_ReadsPatchFromStdin(t *testing.T) {
	for _, mode := range [][]string{nil, {"--3way"}} {
		repo, patch := stdinApplyFixture(t)

		out, err := runHostGitApply(repo, patch, mode...)
		require.NoError(t, err, "mode %v: %s", mode, out)
		got, err := os.ReadFile(filepath.Join(repo, "a.txt"))
		require.NoError(t, err)
		require.Equal(t, "changed\n", string(got), "mode %v", mode)
	}
}

func TestRunHostGitApply_CheckFromStdinWritesNothingAndRejectsBadPatches(t *testing.T) {
	repo, patch := stdinApplyFixture(t)

	out, err := runHostGitApply(repo, patch, "--check")
	require.NoError(t, err, string(out))
	got, err := os.ReadFile(filepath.Join(repo, "a.txt"))
	require.NoError(t, err)
	require.Equal(t, "base\n", string(got), "--check must not modify the tree")

	_, err = runHostGitApply(repo, []byte("diff --git a/a.txt b/a.txt\n--- a/a.txt\n+++ b/a.txt\n@@ -1 +1 @@\n-nope\n+x\n"), "--check")
	require.Error(t, err, "--check on stdin must reject a patch that does not apply")
}
