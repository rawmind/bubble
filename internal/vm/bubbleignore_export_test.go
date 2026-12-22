package vm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHiddenTrackedPathsAreTheTrackedFilesTheCopyLeavesOut(t *testing.T) {
	skipIfNoGit(t)
	dir := t.TempDir()
	initGitRepo(t, dir)
	for name, body := range map[string]string{
		"keep.txt":           "k\n",
		"config/local.json":  "secret\n",
		"config/shared.json": "s\n",
		"vendor/a.txt":       "a\n",
		"vendor/keep.txt":    "v\n",
		"sp ace.txt":         "x\n",
		".bubbleignore":      "config/local.json\nvendor/\nsp ace.txt\n",
	} {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644))
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "base")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config", "untracked.json"), []byte("u\n"), 0o644))

	hidden, err := hiddenTrackedPaths(dir)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"config/local.json", "sp ace.txt", "vendor/a.txt", "vendor/keep.txt"}, strings.Split(strings.TrimSuffix(string(hidden), "\n"), "\n"))
}

func TestHiddenTrackedPathsWithoutABubbleignoreIsEmpty(t *testing.T) {
	dir := t.TempDir()
	orig := runRsyncList
	t.Cleanup(func() { runRsyncList = orig })
	runRsyncList = func(...string) ([]byte, error) {
		t.Fatal("no .bubbleignore means nothing is left out, so there is nothing to ask rsync")
		return nil, nil
	}
	hidden, err := hiddenTrackedPaths(dir)
	require.NoError(t, err)
	require.Nil(t, hidden)
}

func TestExportScriptKeepsFilesTheCopyLeftOut(t *testing.T) {
	skipIfNoGit(t)
	dir := t.TempDir()
	initGitRepo(t, dir)
	for _, name := range []string{"hidden.json", "gone.txt", "back.json", "keep.txt"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(name+"\n"), 0o644))
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "base")
	hostHEAD := runGit(t, dir, "rev-parse", "HEAD")

	require.NoError(t, os.Remove(filepath.Join(dir, "hidden.json")))
	require.NoError(t, os.Remove(filepath.Join(dir, "gone.txt")))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "back.json"), []byte("the agent wrote this\n"), 0o644))
	before := runGit(t, dir, "status", "--porcelain")

	patch, _ := runExportScriptWithHidden(t, dir, hostHEAD, "hidden.json\nback.json\nnot-in-index.json\n")
	require.NotContains(t, patch, "hidden.json", "a file the copy left out is not a deletion")
	require.Contains(t, patch, "gone.txt", "a file the agent deleted still exports as deleted")
	require.Contains(t, patch, "+the agent wrote this", "a file the agent wrote at a left-out path still exports")
	require.Equal(t, before, runGit(t, dir, "status", "--porcelain"), "the agent's own index is untouched")
	leftovers, err := filepath.Glob(filepath.Join(dir, ".git", "bubble-export-*"))
	require.NoError(t, err)
	require.Empty(t, leftovers)
}
