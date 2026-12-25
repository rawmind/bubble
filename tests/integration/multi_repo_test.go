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

func TestIntegration_MultiRepoWritable(t *testing.T) {
	requireRealVM(t)

	bin := buildBinary(t)
	proj := scratchProject(t)
	lib := scratchProject(t)

	require.NoError(t, os.WriteFile(filepath.Join(lib, "lib.txt"), []byte("one\n"), 0o644))
	out, err := hostGit(t, lib, "add", "lib.txt")
	require.NoError(t, err, out)
	out, err = hostGit(t, lib, "commit", "-q", "-m", "lib base")
	require.NoError(t, err, out)
	require.NoError(t, os.WriteFile(filepath.Join(lib, ".git", "info", "exclude"), []byte("hostignored\n"), 0o644))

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

	t.Run("making a read-only repo writable keeps the main repo's work", func(t *testing.T) {
		stdout, stderr, code := runBubbleRun(t, bin, proj, "", "--with", lib+"=lib", "--", "sh", "-c", "echo work > MAINWORK && touch ~/bubble/lib/x 2>/dev/null || echo RO\"\"FAIL")
		require.Equal(t, 0, code, "stderr: %s", stderr)
		require.Contains(t, stdout, "ROFAIL")

		script := `test -f MAINWORK && echo MAIN""KEPT; echo two >> ~/bubble/lib/lib.txt && echo new > ~/bubble/lib/libnew.txt && git -C ~/bubble/lib add lib.txt && echo LIB""WRITE; echo m > newmain.txt`
		stdout, stderr, code = runBubbleRun(t, bin, proj, "", "--with", lib+":rw", "--", "sh", "-c", script)
		require.Equal(t, 0, code, "stderr: %s", stderr)
		require.Contains(t, stdout, "MAINKEPT")
		require.Contains(t, stdout, "LIBWRITE")
		require.Contains(t, stderr, "lib (writable")

		lsOut, err := runBubble(t, bin, proj, "repo", "ls")
		require.NoError(t, err, lsOut)
		require.Contains(t, lsOut, "~/bubble/lib\twritable\t"+lib)
	})

	t.Run("export writes one patch per writable repo", func(t *testing.T) {
		out, err := runBubble(t, bin, proj, "export")
		require.NoError(t, err, out)
		mainPatch, err := os.ReadFile(filepath.Join(cfg.OutputDir(), mainName+".patch"))
		require.NoError(t, err, out)
		libPatch, err := os.ReadFile(filepath.Join(cfg.OutputDir(), "lib.patch"))
		require.NoError(t, err, out)
		require.Contains(t, string(mainPatch), "newmain.txt")
		require.NotContains(t, string(mainPatch), "libnew.txt")
		require.Contains(t, string(libPatch), "libnew.txt")
		require.Contains(t, string(libPatch), "+two")
		require.NotContains(t, string(libPatch), "newmain.txt")
		_, err = os.Stat(cfg.PatchFilePath())
		require.True(t, os.IsNotExist(err))

		out, err = runBubble(t, bin, proj, "export", "--stdout")
		require.Error(t, err)
		require.Contains(t, out, "need --repo <name>")

		only := filepath.Join(t.TempDir(), "only.patch")
		out, err = runBubble(t, bin, proj, "export", "--repo", "lib", "-o", only)
		require.NoError(t, err, out)
		got, err := os.ReadFile(only)
		require.NoError(t, err)
		require.Equal(t, string(libPatch), string(got))
	})

	t.Run("unexported changes block going read-only and removal", func(t *testing.T) {
		_, stderr, code := runBubbleRun(t, bin, proj, "", "--with", lib+":ro", "--", "true")
		require.Equal(t, 125, code)
		require.Contains(t, stderr, "refusing to make repo lib read-only")

		out, err := runBubble(t, bin, proj, "repo", "rm", "lib")
		require.Error(t, err)
		require.Contains(t, out, "refusing to remove repo lib")

		stdout, stderr, code := runBubbleRun(t, bin, proj, "", "--", "sh", "-c", "git -C ~/bubble/lib status --porcelain")
		require.Equal(t, 0, code, "stderr: %s", stderr)
		require.Contains(t, stdout, "M  lib.txt", "the checks must leave the agent's staged change alone")
		require.Contains(t, stdout, "?? libnew.txt")
	})

	t.Run("apply changes no host repo if one patch does not fit", func(t *testing.T) {
		require.NoError(t, os.WriteFile(filepath.Join(lib, "lib.txt"), []byte("host edit\n"), 0o644))
		out, err := runBubble(t, bin, proj, "export", "--apply")
		require.Error(t, err)
		require.Contains(t, out, "no host repo was changed")
		_, err = os.Stat(filepath.Join(proj, "newmain.txt"))
		require.True(t, os.IsNotExist(err), "the main repo must stay untouched when another repo's patch does not fit")
		out, err = hostGit(t, lib, "checkout", "--", "lib.txt")
		require.NoError(t, err, out)
	})

	t.Run("apply lands every repo's patch", func(t *testing.T) {
		out, err := runBubble(t, bin, proj, "export", "--apply")
		require.NoError(t, err, out)
		for _, f := range []string{filepath.Join(proj, "newmain.txt"), filepath.Join(proj, "MAINWORK"), filepath.Join(lib, "libnew.txt")} {
			_, err := os.Stat(f)
			require.NoError(t, err, f)
		}
		data, err := os.ReadFile(filepath.Join(lib, "lib.txt"))
		require.NoError(t, err)
		require.Equal(t, "one\ntwo\n", string(data))
	})

	t.Run("once applied on the host it can go read-only without a commit", func(t *testing.T) {
		_, stderr, code := runBubbleRun(t, bin, proj, "", "--", "sh", "-c", "echo x > ~/bubble/lib/hidden && echo hidden >> ~/bubble/lib/.git/info/exclude && echo x > ~/bubble/lib/hostignored")
		require.Equal(t, 0, code, "stderr: %s", stderr)

		out, err := runBubble(t, bin, proj, "repo", "rm", "lib")
		require.Error(t, err, "the sandbox's own .git/info/exclude must not hide a new file from the check")
		require.Contains(t, out, "refusing to remove repo lib")
		require.Contains(t, out, "1 file changed", "the host's .git/info/exclude, as copied, hides hostignored")

		_, stderr, code = runBubbleRun(t, bin, proj, "", "--", "sh", "-c", "rm ~/bubble/lib/hidden")
		require.Equal(t, 0, code, "stderr: %s", stderr)

		stdout, stderr, code := runBubbleRun(t, bin, proj, "", "--with", lib+":ro", "--", "sh", "-c", "cat ~/bubble/lib/libnew.txt; test -e ~/bubble/lib/hostignored || echo HIDDEN\"\"GONE; touch ~/bubble/lib/y 2>/dev/null || echo RO\"\"AGAIN")
		require.Equal(t, 0, code, "stderr: %s", stderr)
		require.Contains(t, stdout, "new")
		require.Contains(t, stdout, "HIDDENGONE", "going read-only copies the repo in again from the host")
		require.Contains(t, stdout, "ROAGAIN")

		out, err = runBubble(t, bin, proj, "repo", "rm", "lib")
		require.NoError(t, err, out)
	})
}

func TestIntegration_SharedMultiRepoWritable(t *testing.T) {
	requireRealVM(t)

	bin := buildBinary(t)
	proj := scratchProject(t)
	other := scratchProject(t)
	lib := scratchProject(t)
	otherLib := scratchProject(t)
	t.Cleanup(func() { destroySharedBestEffort(t, bin, proj) })

	for _, dir := range []string{lib, otherLib} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "lib.txt"), []byte("one\n"), 0o644))
		out, err := hostGit(t, dir, "add", "lib.txt")
		require.NoError(t, err, out)
		out, err = hostGit(t, dir, "commit", "-q", "-m", "lib base")
		require.NoError(t, err, out)
	}

	outputDir := func(dir string) string {
		name, err := naming.NameWithPostfix(dir)
		require.NoError(t, err)
		cfg, err := config.New(name)
		require.NoError(t, err)
		t.Cleanup(func() { _ = os.RemoveAll(cfg.OutputDir()) })
		return cfg.OutputDir()
	}
	projOut, otherOut := outputDir(proj), outputDir(other)

	t.Run("two projects each get their own writable lib", func(t *testing.T) {
		stdout, stderr, code := runBubbleRun(t, bin, proj, "", "--shared", "--with", lib+"=lib:rw", "--", "sh", "-c",
			`echo two >> ~/bubble/lib/lib.txt && echo new > ~/bubble/lib/libnew.txt && git -C ~/bubble/lib add lib.txt && echo m > newmain.txt && echo PROJ""WRITE`)
		require.Equal(t, 0, code, "stderr: %s", stderr)
		require.Contains(t, stdout, "PROJWRITE")
		require.Contains(t, stderr, "lib (writable")

		stdout, stderr, code = runBubbleRun(t, bin, other, "", "--shared", "--with", otherLib+"=lib:rw", "--", "sh", "-c",
			`test ! -f ~/bubble/lib/libnew.txt && echo OTHER""CLEAN && echo three >> ~/bubble/lib/lib.txt`)
		require.Equal(t, 0, code, "stderr: %s", stderr)
		require.Contains(t, stdout, "OTHERCLEAN", "another project's lib must not see this project's changes")

		lsOut, err := runBubble(t, bin, proj, "repo", "ls")
		require.NoError(t, err, lsOut)
		require.Contains(t, lsOut, "~/bubble/lib\twritable\t"+lib)
		lsOut, err = runBubble(t, bin, other, "repo", "ls")
		require.NoError(t, err, lsOut)
		require.Contains(t, lsOut, "~/bubble/lib\twritable\t"+otherLib)

		for _, dir := range []string{proj, other} {
			statusOut, err := runBubble(t, bin, dir, "status")
			require.NoError(t, err, statusOut)
			require.Regexp(t, `VM name:\s+bubble-shared\n`, statusOut, "both projects must run in the shared VM")
		}
	})

	t.Run("export writes each project's own patches", func(t *testing.T) {
		out, err := runBubble(t, bin, proj, "export")
		require.NoError(t, err, out)
		libPatch, err := os.ReadFile(filepath.Join(projOut, "lib.patch"))
		require.NoError(t, err, out)
		require.Contains(t, string(libPatch), "libnew.txt")
		require.Contains(t, string(libPatch), "+two")
		require.NotContains(t, string(libPatch), "+three")
		mainPatch, err := os.ReadFile(filepath.Join(projOut, filepath.Base(proj)+".patch"))
		require.NoError(t, err, out)
		require.Contains(t, string(mainPatch), "newmain.txt")

		out, err = runBubble(t, bin, other, "export", "--repo", "lib")
		require.NoError(t, err, out)
		otherPatch, err := os.ReadFile(filepath.Join(otherOut, "lib.patch"))
		require.NoError(t, err, out)
		require.Contains(t, string(otherPatch), "+three")
		require.NotContains(t, string(otherPatch), "libnew.txt")
	})

	t.Run("unexported changes block going read-only and keep the agent's index", func(t *testing.T) {
		_, stderr, code := runBubbleRun(t, bin, proj, "", "--shared", "--with", lib+":ro", "--", "true")
		require.Equal(t, 125, code)
		require.Contains(t, stderr, "refusing to make repo lib read-only")

		out, err := runBubble(t, bin, proj, "repo", "rm", "lib")
		require.Error(t, err)
		require.Contains(t, out, "refusing to remove repo lib")

		stdout, stderr, code := runBubbleRun(t, bin, proj, "", "--shared", "--", "sh", "-c", "git -C ~/bubble/lib status --porcelain")
		require.Equal(t, 0, code, "stderr: %s", stderr)
		require.Contains(t, stdout, "M  lib.txt")
		require.Contains(t, stdout, "?? libnew.txt")
	})

	t.Run("apply lands both repos and then it can go read-only", func(t *testing.T) {
		out, err := runBubble(t, bin, proj, "export", "--apply")
		require.NoError(t, err, out)
		data, err := os.ReadFile(filepath.Join(lib, "lib.txt"))
		require.NoError(t, err)
		require.Equal(t, "one\ntwo\n", string(data))
		_, err = os.Stat(filepath.Join(proj, "newmain.txt"))
		require.NoError(t, err)

		stdout, stderr, code := runBubbleRun(t, bin, proj, "", "--shared", "--with", lib+":ro", "--", "sh", "-c", "touch ~/bubble/lib/y 2>/dev/null || echo RO\"\"NOW")
		require.Equal(t, 0, code, "stderr: %s", stderr)
		require.Contains(t, stdout, "RONOW")

		out, err = runBubble(t, bin, proj, "repo", "rm", "lib")
		require.NoError(t, err, out)
	})

	t.Run("the other project's writable lib is untouched", func(t *testing.T) {
		stdout, stderr, code := runBubbleRun(t, bin, other, "", "--shared", "--", "sh", "-c", "cat ~/bubble/lib/lib.txt; touch ~/bubble/lib/z && echo STILL\"\"RW")
		require.Equal(t, 0, code, "stderr: %s", stderr)
		require.Contains(t, stdout, "three")
		require.Contains(t, stdout, "STILLRW")
	})
}
