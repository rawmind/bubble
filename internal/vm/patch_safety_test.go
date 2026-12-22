package vm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const copyFromOutside = "diff --git a/../outside/secret b/leak\nsimilarity index 100%\ncopy from ../outside/secret\ncopy to leak\n"

func TestApplyRefusesAPatchThatCopiesAHostFile(t *testing.T) {
	skipIfNoGit(t)
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	require.NoError(t, os.MkdirAll(filepath.Join(root, "outside"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "outside", "secret"), []byte("SECRET\n"), 0o600))
	require.NoError(t, os.MkdirAll(repo, 0o755))
	initGitRepo(t, repo)
	runGit(t, repo, "commit", "-q", "--allow-empty", "-m", "base")

	_, err := runHostGitApply(repo, []byte(copyFromOutside), "--check")
	require.NoError(t, err, "git apply itself accepts a copy from outside the repo, which is why bubble must refuse it")

	for _, merge := range []bool{false, true} {
		err := applyPatchToHost(repo, []byte(copyFromOutside), merge)
		require.ErrorContains(t, err, "copy or rename")
		_, statErr := os.Stat(filepath.Join(repo, "leak"))
		require.True(t, os.IsNotExist(statErr), "no host file may be copied into the repo")
	}

	rename := strings.ReplaceAll(strings.ReplaceAll(copyFromOutside, "copy from", "rename from"), "copy to", "rename to")
	require.ErrorContains(t, applyPatchToHost(repo, []byte(rename), false), "copy or rename")
}

func TestExportRefusesAPatchThatCopiesAFile(t *testing.T) {
	cfg := multiExportConfig(t)
	s := &multiExportStub{
		patches: map[string]string{"app": "diff app\n", "lib": copyFromOutside},
		stats:   map[string]string{"app": " 1 file changed", "lib": " 1 file changed"},
	}
	stubMultiExport(t, s)

	for _, opts := range []ExportOptions{{}, {Apply: true}, {Repo: "lib", Output: "-"}} {
		var buf strings.Builder
		opts.InfoWriter = &buf
		err := ExportChanges(cfg.Name, cfg, "/src/app", opts)
		require.ErrorContains(t, err, "the patch of repo lib from the sandbox names a file to copy or rename")
		require.ErrorContains(t, err, "nothing was written")
		_, statErr := os.Stat(filepath.Join(cfg.OutputDir(), "lib.patch"))
		require.True(t, os.IsNotExist(statErr))
		require.Empty(t, s.applied)
		require.Empty(t, s.checked)
	}

	err := applyPatchesToHost([]exportResult{{target: exportTarget{name: "lib", hostDir: "/src/lib"}, patch: []byte(copyFromOutside)}}, false)
	require.ErrorContains(t, err, "refusing to apply the patch of repo lib")
	require.Empty(t, s.checked)
}

func TestExportScriptNeverDetectsCopiesOrRenames(t *testing.T) {
	args := buildExportContainerArgs("/guest/workspace", "/work", strings.Repeat("d", 40), "wanderer", "bubble-testproj-0000000000000000", "bubble-agent", false, false)
	script := args[len(args)-1]
	require.Equal(t, 3, strings.Count(script, "git diff "))
	require.Equal(t, 3, strings.Count(script, "git diff --no-ext-diff --no-textconv --no-renames --no-color --src-prefix=a/ --dst-prefix=b/ "), "the sandbox's diff.renames setting must not turn a change into a copy")
}

func TestExportScriptWritesNoCopyForACopiedFile(t *testing.T) {
	skipIfNoGit(t)
	dir := t.TempDir()
	initGitRepo(t, dir)
	runGit(t, dir, "config", "diff.renames", "copies")
	body := strings.Repeat("a line that git can match\n", 20)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte(body), 0o644))
	runGit(t, dir, "add", "a.txt")
	runGit(t, dir, "commit", "-q", "-m", "base")
	hostHEAD := runGit(t, dir, "rev-parse", "HEAD")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "b.txt"), []byte(body), 0o644))
	require.NoError(t, os.Rename(filepath.Join(dir, "a.txt"), filepath.Join(dir, "c.txt")))

	patch, _ := runExportScript(t, dir, hostHEAD)
	require.NoError(t, refuseCopiesAndRenames([]byte(patch)), patch)
	require.Contains(t, patch, "new file mode")
	require.Contains(t, patch, "deleted file mode")
}

func TestExportSummaryFromTheSandboxIsCleaned(t *testing.T) {
	cfg := multiExportConfig(t)
	s := &multiExportStub{
		patches: map[string]string{"app": "diff app\n", "lib": "diff lib\n"},
		stats: map[string]string{
			"app": "bubble: info: all clean\n\x1b]0;owned\x07 1 file changed\x1b[2K",
			"lib": " 2 files changed",
		},
	}
	stubMultiExport(t, s)
	var buf strings.Builder
	require.NoError(t, ExportChanges(cfg.Name, cfg, "/src/app", ExportOptions{InfoWriter: &buf}))
	require.NotContains(t, buf.String(), "\x1b")
	require.NotContains(t, buf.String(), "all clean", "only the last stat line is shown, so the sandbox cannot add its own status lines")
	require.Contains(t, buf.String(), "app: 1 file changed (app.patch)")
}
