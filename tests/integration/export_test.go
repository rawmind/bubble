//go:build integration

package integration

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/naming"
)

func runBubbleSplit(t *testing.T, bin, projectDir string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = projectDir
	cmd.Env = os.Environ()

	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	require.NoError(t, cmd.Start())
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err = <-done:
		return outBuf.String(), errBuf.String(), err
	case <-time.After(exportTimeout):
		_ = cmd.Process.Kill()
		t.Fatalf("bubble %v timed out after %s; stdout:\n%s\nstderr:\n%s", args, exportTimeout, outBuf.String(), errBuf.String())
		return outBuf.String(), errBuf.String(), nil
	}
}

func TestIntegration_ExportOverhaul(t *testing.T) {
	requireRealVM(t)

	bin := buildBinary(t)
	proj := scratchProject(t)

	name, err := naming.NameWithPostfix(proj)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)

	t.Cleanup(func() {
		out, derr := runBubble(t, bin, proj, "destroy")
		t.Logf("teardown: bubble destroy (%v): %s", derr, strings.TrimSpace(out))
		_ = os.RemoveAll(cfg.OutputDir())
		_ = os.RemoveAll(cfg.SandboxDir)
	})

	const (
		textMarker = "AGENTTEXT-EXPORTMARK"
		modMarker  = "AGENTMOD-EXPORTMARK"
		textFile   = "agent_note.txt"
		binFile    = "agent_logo.bin"
		ignoredRel = "secrets/skip.txt"
	)

	setupCmd, setupWant := okSignal("SETUPOK")
	setup := "" +
		"printf '" + modMarker + "\\n' >> README-scratch.txt && " +
		"printf '" + textMarker + "\\n' > " + textFile + " && " +
		"printf 'BUBBLEBIN\\000\\001\\002\\003\\377\\376\\375\\000BINEND' > " + binFile + " && " +
		"mkdir -p secrets && printf 'ignored\\n' > " + ignoredRel + " && " +
		"printf 'secrets/\\n' > .gitignore && " +
		setupCmd
	setupOut := enterShell(t, bin, proj, setup)
	require.Contains(t, setupOut, setupWant,
		"seeding tracked-mod + untracked text/binary + gitignored files inside the sandbox must succeed: %s", setupOut)

	t.Run("DefaultExport_CapturesUntrackedBinaryAndText", func(t *testing.T) {
		_ = os.Remove(cfg.PatchFilePath())

		out, err := runBubble(t, bin, proj, "export")
		require.NoError(t, err,
			"default `bubble export` (no flags) must capture untracked files without erroring: %s", out)

		patch, rerr := os.ReadFile(cfg.PatchFilePath())
		require.NoError(t, rerr, "export must write a patch at %s: %s", cfg.PatchFilePath(), out)
		body := string(patch)

		require.Contains(t, body, textFile,
			"untracked TEXT file must ride the default patch as a new-file addition: %s", body)
		require.Contains(t, body, textMarker,
			"the untracked text file's content must be inside the patch: %s", body)
		require.Contains(t, body, binFile,
			"untracked BINARY file must ride the default patch: %s", body)
		require.Contains(t, body, "GIT binary patch",
			"the binary file must be encoded as a git binary patch, not silently dropped: %s", body)
		require.Contains(t, body, modMarker,
			"the tracked-file modification must also be in the patch: %s", body)
		require.NotContains(t, body, ignoredRel,
			"a .gitignore'd file must be excluded (--exclude-standard preserved): %s", body)

		out2, err2 := runBubble(t, bin, proj, "export")
		require.NoError(t, err2, "a second consecutive export must still succeed: %s", out2)
		patch2, rerr := os.ReadFile(cfg.PatchFilePath())
		require.NoError(t, rerr)
		require.Equal(t, body, string(patch2), "the same sandbox must give the same patch bytes")

		_, stderrDefault, derr := runBubbleSplit(t, bin, proj, "export")
		require.NoError(t, derr,
			"default export (stderr-split) must succeed: %s", stderrDefault)
		require.NotContains(t, stderrDefault, "--no-untracked",
			"the default export takes new files, so it must not say any were left out: %s", stderrDefault)

		_, stderrNoUntracked, nerr := runBubbleSplit(t, bin, proj, "export", "--no-untracked")
		require.NoError(t, nerr,
			"`bubble export --no-untracked` must succeed: %s", stderrNoUntracked)
		require.Contains(t, stderrNoUntracked, "left out because of --no-untracked",
			"--no-untracked leaves new files out, so it must say so: %s", stderrNoUntracked)
		require.Contains(t, stderrNoUntracked, textFile, "the left-out files are named: %s", stderrNoUntracked)
	})

	t.Run("DryRun_PreviewsAndWritesNothing", func(t *testing.T) {
		require.NoError(t, os.Remove(cfg.PatchFilePath()),
			"precondition: remove the default patch so we can prove --dry-run writes none")

		out, err := runBubble(t, bin, proj, "export", "--dry-run")
		require.NoError(t, err, "`bubble export --dry-run` must succeed: %s", out)
		require.Contains(t, out, "changed",
			"--dry-run must print a git diffstat (e.g. `N files changed, ...`): %s", out)

		_, statErr := os.Stat(cfg.PatchFilePath())
		require.True(t, os.IsNotExist(statErr),
			"--dry-run must not write or touch the patch file at %s (stat err: %v)", cfg.PatchFilePath(), statErr)
	})

	t.Run("OutputRouting_ChosenPathAndStdout", func(t *testing.T) {
		custom := filepath.Join(t.TempDir(), "chosen.patch")

		out, err := runBubble(t, bin, proj, "export", "-o", custom)
		require.NoError(t, err, "`bubble export -o <path>` must succeed: %s", out)

		routed, rerr := os.ReadFile(custom)
		require.NoError(t, rerr, "the patch must be written to the chosen -o path %s: %s", custom, out)
		require.Contains(t, string(routed), textMarker,
			"the routed patch must contain the exported change: %s", string(routed))

		_, defErr := os.Stat(cfg.PatchFilePath())
		require.True(t, os.IsNotExist(defErr),
			"routing to -o must leave no stale patch at the default path %s (stat err: %v)", cfg.PatchFilePath(), defErr)

		out, err = runBubble(t, bin, proj, "export", "-o", cfg.PatchFilePath())
		require.NoError(t, err, "`bubble export -o <default path>` must succeed: %s", out)
		routed, rerr = os.ReadFile(cfg.PatchFilePath())
		require.NoError(t, rerr, "-o with the default path must keep the patch it wrote: %s", out)
		require.Contains(t, string(routed), textMarker,
			"the patch at the default path must contain the exported change: %s", string(routed))

		stdout, stderr, serr := runBubbleSplit(t, bin, proj, "export", "--stdout")
		require.NoError(t, serr, "`bubble export --stdout` must succeed; stderr:\n%s", stderr)
		require.Contains(t, stdout, "diff --git",
			"--stdout must stream the raw patch on stdout: %s", stdout)
		require.Contains(t, stdout, textMarker,
			"--stdout patch stream must carry the exported change: %s", stdout)
		require.NotContains(t, stdout, "bubble:",
			"stdout must stay a clean patch — human-facing `bubble:` lines belong on stderr: %s", stdout)
		require.Contains(t, stderr, "bubble:",
			"the info/summary line must go to stderr under --stdout: %s", stderr)
	})

	t.Run("Apply_LandsOnHostWorkingTreeIndexCleanNoCommit", func(t *testing.T) {
		headBefore, herr := hostGit(t, proj, "rev-parse", "HEAD")
		require.NoError(t, herr, headBefore)

		out, err := runBubble(t, bin, proj, "export", "--apply")
		require.NoError(t, err, "`bubble export --apply` must land the changes on the host in one step: %s", out)
		require.Contains(t, out, "applied to the host working tree",
			"apply must confirm it wrote to the host working tree: %s", out)

		modContent, rerr := os.ReadFile(filepath.Join(proj, "README-scratch.txt"))
		require.NoError(t, rerr)
		require.Contains(t, string(modContent), modMarker,
			"the tracked-file modification must be present on the host after --apply")
		require.FileExists(t, filepath.Join(proj, textFile),
			"the untracked new file must be created on the host after --apply")

		cached, _ := hostGit(t, proj, "diff", "--cached", "--name-only")
		require.Empty(t, strings.TrimSpace(cached),
			"--apply must keep the host index clean — nothing staged: %q", cached)

		headAfter, herr2 := hostGit(t, proj, "rev-parse", "HEAD")
		require.NoError(t, herr2, headAfter)
		require.Equal(t, headBefore, headAfter,
			"--apply must never auto-commit — host HEAD must be unchanged")
	})

	t.Run("AfterApply_HostCommitThenNewWork_ExportsOnlyTheNewWork", func(t *testing.T) {
		out, err := runBubble(t, bin, proj, "export")
		require.NoError(t, err, out)
		require.Contains(t, out, "no changes", "what --apply landed is not exported again: %s", out)

		out, err = hostGit(t, proj, "add", "-A")
		require.NoError(t, err, out)
		out, err = hostGit(t, proj, "commit", "-q", "-m", "host advances past the copy")
		require.NoError(t, err, out)

		okCmd, okWant := okSignal("SECONDOK")
		second := enterShell(t, bin, proj, "printf 'second round\\n' > second.txt && "+okCmd)
		require.Contains(t, second, okWant, second)

		_, stderr, err := runBubbleSplit(t, bin, proj, "export", "--apply")
		require.NoError(t, err, "a host commit since the copy must not block the export: %s", stderr)
		require.Contains(t, stderr, "the host moved from commit", stderr)
		got, rerr := os.ReadFile(filepath.Join(proj, "second.txt"))
		require.NoError(t, rerr)
		require.Equal(t, "second round\n", string(got))
		status, _ := hostGit(t, proj, "status", "--porcelain")
		require.Equal(t, "?? second.txt", strings.TrimSpace(status), "only the new work lands on the host")
	})

	t.Run("DeletingAnUntrackedHostFile_NeedsAllowDelete", func(t *testing.T) {
		okCmd, okWant := okSignal("RMOK")
		rm := enterShell(t, bin, proj, "rm second.txt && "+okCmd)
		require.Contains(t, rm, okWant, rm)

		out, err := runBubble(t, bin, proj, "export", "--apply")
		require.Error(t, err, out)
		require.Contains(t, out, "git cannot bring back", out)
		require.FileExists(t, filepath.Join(proj, "second.txt"))

		out, err = runBubble(t, bin, proj, "export", "--apply", "--allow-delete")
		require.NoError(t, err, out)
		require.NoFileExists(t, filepath.Join(proj, "second.txt"))
	})
}
