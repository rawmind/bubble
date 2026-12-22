//go:build integration

package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/naming"
)

func TestIntegration_MultiRepoReadOnly(t *testing.T) {
	requireRealVM(t)

	bin := buildBinary(t)
	proj := scratchProject(t)
	lib := scratchProject(t)
	lib2 := scratchProject(t)

	require.NoError(t, os.WriteFile(filepath.Join(lib, ".bubbleignore"), []byte("secret.txt\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(lib, "secret.txt"), []byte("do not copy\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(lib, "lib.txt"), []byte("LIBCONTENT\n"), 0o644))
	out, err := hostGit(t, lib, "add", "lib.txt", ".bubbleignore")
	require.NoError(t, err, out)
	out, err = hostGit(t, lib, "commit", "-q", "-m", "lib base")
	require.NoError(t, err, out)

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

	mainName := filepath.Base(proj)

	t.Run("an added repo is copied read-only next to the main one", func(t *testing.T) {
		script := `pwd; ls ~/bubble; cat ~/bubble/lib/lib.txt; ` +
			`test ! -e ~/bubble/lib/secret.txt && echo NO""SECRET; ` +
			`touch ~/bubble/lib/new 2>/dev/null || echo RO""FAIL; ` +
			`rm ~/bubble/lib/lib.txt 2>/dev/null || echo RM""FAIL; ` +
			`git -C ~/bubble/lib log --format=%s -1; ` +
			`touch MAINWRITE && echo MAIN""OK; ` +
			`[ "$BUBBLE_DIR" = "$PWD" ] && echo BUBBLE""DIROK`
		stdout, stderr, code := runBubbleRun(t, bin, proj, "", "--with", lib+"=lib", "--", "sh", "-c", script)
		require.Equal(t, 0, code, "stdout: %s\nstderr: %s", stdout, stderr)
		require.Contains(t, stdout, "/bubble/"+mainName+"\n", "the command must start in the main repo's folder")
		require.Contains(t, stdout, "LIBCONTENT")
		require.Contains(t, stdout, "NOSECRET", "the added repo's own .bubbleignore must be honoured")
		require.Contains(t, stdout, "ROFAIL", "the added repo must not be writable")
		require.Contains(t, stdout, "RMFAIL", "the added repo must not be writable")
		require.Contains(t, stdout, "lib base", "git must work in a read-only repo")
		require.Contains(t, stdout, "MAINOK")
		require.Contains(t, stdout, "BUBBLEDIROK", "BUBBLE_DIR must point at the main repo's folder")
		require.Contains(t, stderr, "repos in this workspace")
		require.Contains(t, stderr, "lib (read-only")
	})

	t.Run("the list is remembered and a second repo can be added from a shell", func(t *testing.T) {
		okCmd, okWant := okSignal("SECONDREPO")
		got := enterShellWithArgs(t, bin, proj,
			`test -f ~/bubble/lib/lib.txt && test -f ~/bubble/lib2/README-scratch.txt && test -f MAINWRITE && `+okCmd,
			"--with", lib2+"=lib2")
		require.Contains(t, got, okWant, "shell output: %s", got)

		lsOut, err := runBubble(t, bin, proj, "repo", "ls")
		require.NoError(t, err, lsOut)
		require.Contains(t, lsOut, "~/bubble/"+mainName+"\tmain, writable")
		require.Contains(t, lsOut, "~/bubble/lib\tread-only\t"+lib)
		require.Contains(t, lsOut, "~/bubble/lib2\tread-only\t"+lib2)
	})

	t.Run("a moved host commit is noted and reset --repo copies only that repo", func(t *testing.T) {
		require.NoError(t, os.WriteFile(filepath.Join(lib, "lib.txt"), []byte("LIBUPDATED\n"), 0o644))
		out, err := hostGit(t, lib, "commit", "-q", "-am", "lib update")
		require.NoError(t, err, out)

		stdout, stderr, code := runBubbleRun(t, bin, proj, "", "--", "sh", "-c", "cat ~/bubble/lib/lib.txt")
		_ = stdout
		require.Contains(t, stderr, "repo lib was copied from host commit", "code %d", code)
		require.Contains(t, stderr, "bubble reset --repo lib")

		out, err = runBubble(t, bin, proj, "reset", "--repo", "lib")
		require.NoError(t, err, out)

		stdout, stderr, code = runBubbleRun(t, bin, proj, "", "--", "sh", "-c", "cat ~/bubble/lib/lib.txt; test -f MAINWRITE && echo MAIN\"\"KEPT")
		require.Equal(t, 0, code, "stderr: %s", stderr)
		require.Contains(t, stdout, "LIBUPDATED")
		require.Contains(t, stdout, "MAINKEPT", "resetting one added repo must keep the main repo's work")
		require.NotContains(t, stderr, "was copied from host commit")
	})

	t.Run("repo rm removes the copy and leaves the host folder alone", func(t *testing.T) {
		out, err := runBubble(t, bin, proj, "repo", "rm", "lib")
		require.NoError(t, err, out)
		_, err = os.Stat(filepath.Join(lib, "lib.txt"))
		require.NoError(t, err, "the host folder must be untouched")

		stdout, stderr, code := runBubbleRun(t, bin, proj, "", "--", "sh", "-c", "test ! -e ~/bubble/lib && test -f ~/bubble/lib2/README-scratch.txt && echo RM\"\"OK")
		require.Equal(t, 0, code, "stderr: %s", stderr)
		require.Contains(t, stdout, "RMOK")
	})

	t.Run("a repo whose host folder is gone stops the start", func(t *testing.T) {
		moved := lib2 + "-moved"
		require.NoError(t, os.Rename(lib2, moved))
		t.Cleanup(func() { _ = os.Rename(moved, lib2) })
		_, stderr, code := runBubbleRun(t, bin, proj, "", "--", "true")
		require.Equal(t, 125, code)
		require.Contains(t, stderr, "repo lib2 can no longer be copied in")
	})
}

func TestIntegration_SharedMultiRepoFirstShell(t *testing.T) {
	requireRealVM(t)

	bin := buildBinary(t)
	proj := scratchProject(t)
	lib := scratchProject(t)
	t.Cleanup(func() { destroySharedBestEffort(t, bin, proj) })

	okCmd, okWant := okSignal("SHAREDFIRST")
	got := enterShellWithArgs(t, bin, proj,
		`test -f README-scratch.txt && test -f ~/bubble/lib/README-scratch.txt && touch MAINWRITE && `+okCmd,
		"--shared", "--with", lib+"=lib")
	require.Contains(t, got, okWant, "the first shell in a new shared VM with an added repo must start: %s", got)

	other := scratchProject(t)
	okCmd, okWant = okSignal("SECONDPROJECT")
	got = enterShellWithArgs(t, bin, other, `test -f README-scratch.txt && `+okCmd, "--shared")
	require.Contains(t, got, okWant, "another project in the same shared VM must still start: %s", got)
}
