package vm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/export"
)

func testJail() jailSpec {
	return jailSpec{
		sandboxDir: "/sb",
		guestHome:  "/home/u.guest",
		vmName:     "bubble-x",
		image:      "bubble-agent",
		label:      "proj",
		uid:        "1001",
		gid:        "1002",
		source:     "/home/u.guest/workspace",
		timeout:    90 * time.Second,
	}
}

func readerFor(lock workspaceLock, j jailSpec) export.Reader {
	return func(stdin []byte, script string, consume func(io.Reader) error) error {
		return runJail(lock, j, stdin, script, consume)
	}
}

func readListing(r io.Reader) (string, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return "", err
	}
	if !strings.HasSuffix(string(data), "end 0\x00") {
		return "", export.ErrListCutOff
	}
	return string(data), nil
}

func listCopy(read export.Reader) (listing string, err error) {
	err = read(nil, "find .", func(r io.Reader) error {
		var perr error
		listing, perr = readListing(r)
		return perr
	})
	return listing, err
}

func testLock() workspaceLock {
	held := new(atomic.Bool)
	held.Store(true)
	return workspaceLock{sandboxDir: "/sb", held: held}
}

func TestJailArgsConfineTheRead(t *testing.T) {
	args := testJail().args("bubble-jail-1", false, "find .")
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"sudo nerdctl run --rm --pull never --name bubble-jail-1 --label " + jailLabelKey + "=proj",
		"--runtime " + sandboxRuntime,
		"--read-only",
		"--network none",
		"--cap-drop ALL",
		"--security-opt=" + sandboxSecurityOpt,
		"--user 1001:1002",
		"--label " + exportLabelKey + "=proj",
		"--mount type=bind,src=/home/u.guest/workspace,dst=/w,ro,bind-nonrecursive=true",
		"--workdir /w",
		"--env LC_ALL=C",
		"--env TZ=UTC",
	} {
		require.Contains(t, joined, want)
	}
	require.NotContains(t, args, "-i")
	require.NotContains(t, joined, "-v ")
	tail := args[len(args)-9:]
	require.Equal(t, []string{"--entrypoint", "timeout", "bubble-agent", "-s", "KILL", "90", "sh", "-c", "find ."}, tail)

	withStdin := testJail().args("bubble-jail-1", true, "tar")
	require.Contains(t, withStdin, "-i")
}

func TestCheckJailSourcePassesTheCopyAndUser(t *testing.T) {
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })
	var got []string
	runShellExec = func(name string, args ...string) ([]byte, error) {
		got = append([]string{name}, args...)
		return []byte("bubble-jail: ok\n"), nil
	}
	require.NoError(t, checkJailSource(testJail()))
	require.Equal(t, []string{"bubble-x", "sudo", "sh", "-c", jailSourceCheckScript, "jail-check", "/home/u.guest/workspace", "1001", "/home/u.guest"}, got)
}

func TestCheckJailSourceRefusesWithTheReason(t *testing.T) {
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })
	runShellExec = func(string, ...string) ([]byte, error) {
		return []byte("bubble-jail: a parent is writable by the sandbox user: /home/u.guest\n"), errors.New("exit status 3")
	}
	err := checkJailSource(testJail())
	require.ErrorContains(t, err, "refusing to read the sandbox copy at /home/u.guest/workspace: a parent is writable by the sandbox user: /home/u.guest")

	runShellExec = func(string, ...string) ([]byte, error) { return []byte("ssh: broken"), errors.New("exit status 255") }
	require.Error(t, checkJailSource(testJail()))

	runShellExec = func(string, ...string) ([]byte, error) { return []byte("something else"), nil }
	require.Error(t, checkJailSource(testJail()), "an answer without the ok line is a refusal")
}

func TestRunJailReportsListingAndCommandFailures(t *testing.T) {
	origShell, origJail := runShellExec, runJailCommand
	t.Cleanup(func() { runShellExec, runJailCommand = origShell, origJail })
	runShellExec = func(string, ...string) ([]byte, error) { return []byte("bubble-jail: ok"), nil }

	runJailCommand = func(_ string, _ time.Duration, _ []byte, consume func(io.Reader) error, _ ...string) ([]byte, error) {
		return nil, consume(strings.NewReader("f 644 1 1.0 1.0 a\x00"))
	}
	_, err := listCopy(readerFor(testLock(), testJail()))
	require.ErrorContains(t, err, "cut off before its end marker")

	runJailCommand = func(_ string, _ time.Duration, _ []byte, consume func(io.Reader) error, _ ...string) ([]byte, error) {
		require.NoError(t, consume(strings.NewReader("f 644 1 1.0 1.0 a\x00end 0\x00")))
		return []byte("image not found\x1b[31m"), errors.New("exit status 1")
	}
	_, err = listCopy(readerFor(testLock(), testJail()))
	require.ErrorIs(t, err, errJailFailed)
	require.ErrorContains(t, err, "image not found")
	require.NotContains(t, err.Error(), "\x1b")

	runJailCommand = func(_ string, _ time.Duration, _ []byte, consume func(io.Reader) error, _ ...string) ([]byte, error) {
		return nil, consume(strings.NewReader("f 644 1 1.0 1.0 a\x00end 0\x00"))
	}
	entries, err := listCopy(readerFor(testLock(), testJail()))
	require.NoError(t, err)
	require.Equal(t, "f 644 1 1.0 1.0 a\x00end 0\x00", entries)

	runShellExec = func(string, ...string) ([]byte, error) {
		return []byte("bubble-jail: not a real directory: /x"), errors.New("exit status 3")
	}
	called := false
	runJailCommand = func(string, time.Duration, []byte, func(io.Reader) error, ...string) ([]byte, error) {
		called = true
		return nil, nil
	}
	_, err = listCopy(readerFor(testLock(), testJail()))
	require.ErrorContains(t, err, "not a real directory")
	require.False(t, called, "nothing is read when the source check fails")
}

func TestAReadErrorOfTheExportIsPassedOnUnchanged(t *testing.T) {
	origShell, origJail := runShellExec, runJailCommand
	t.Cleanup(func() { runShellExec, runJailCommand = origShell, origJail })
	runShellExec = func(string, ...string) ([]byte, error) { return []byte("bubble-jail: ok"), nil }
	runJailCommand = func(_ string, _ time.Duration, _ []byte, consume func(io.Reader) error, _ ...string) ([]byte, error) {
		return nil, consume(strings.NewReader(""))
	}
	want := fmt.Errorf("while reading: %w", &export.ListingError{})
	err := readerFor(testLock(), testJail())(nil, "find .", func(io.Reader) error { return want })
	require.Same(t, want, err)
}

func TestJailSourceMustBeACleanAbsolutePath(t *testing.T) {
	for _, src := range []string{"/home/u.guest/workspace", "/a"} {
		require.NoError(t, validateJailSource(src), src)
	}
	for _, src := range []string{"", "/", "rel/x", "/a/", "/a//b", "/a/./b", "/a/../b", "/a,ro=false", "/a\nb"} {
		require.Error(t, validateJailSource(src), "%q", src)
	}
	j := testJail()
	j.source = "/x/link/"
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })
	called := false
	runShellExec = func(string, ...string) ([]byte, error) { called = true; return []byte("bubble-jail: ok"), nil }
	require.Error(t, checkJailSource(j))
	require.False(t, called, "an unclean source never reaches the VM")
}

func TestJailTimeoutIsAtLeastOneSecond(t *testing.T) {
	for in, want := range map[time.Duration]int{0: 1, time.Millisecond: 1, time.Second: 1, 1500 * time.Millisecond: 2, 90 * time.Second: 90} {
		j := testJail()
		j.timeout = in
		require.Equal(t, want, j.timeoutSeconds(), "%s", in)
		require.Contains(t, strings.Join(j.args("n", false, "x"), " "), " KILL "+strconv.Itoa(want)+" sh -c x")
	}
}

func runCheckScript(t *testing.T, src, uid string) (string, error) {
	t.Helper()
	return runCheckScriptHome(t, src, uid, "/nonexistent-home")
}

func runCheckScriptHome(t *testing.T, src, uid, home string) (string, error) {
	t.Helper()
	out, err := exec.Command("sh", "-c", jailSourceCheckScript, "jail-check", src, uid, home).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func TestJailSourceCheckScript(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	requireCheckableTemp(t, base)
	me := strconv.Itoa(os.Getuid())

	safe := filepath.Join(base, "safe", "copy")
	require.NoError(t, os.MkdirAll(safe, 0o755))
	require.NoError(t, os.Chmod(filepath.Join(base, "safe"), 0o755))
	out, err := runCheckScript(t, safe, "4294967000")
	require.NoError(t, err)
	require.Equal(t, "bubble-jail: ok", out)

	out, err = runCheckScript(t, safe, me)
	require.Error(t, err)
	require.Contains(t, out, "a parent belongs to the sandbox user")

	for _, mode := range []os.FileMode{0o775, 0o757, 0o777} {
		dir := filepath.Join(base, "open"+strconv.FormatUint(uint64(mode), 8), "copy")
		require.NoError(t, os.MkdirAll(dir, 0o755))
		require.NoError(t, os.Chmod(filepath.Dir(dir), mode))
		out, err = runCheckScript(t, dir, "4294967000")
		require.Error(t, err, "mode %o", mode)
		require.Contains(t, out, "writable by its group or by others")
	}

	require.NoError(t, os.Symlink(filepath.Join(base, "safe"), filepath.Join(base, "link")))
	out, err = runCheckScript(t, filepath.Join(base, "link", "copy"), "4294967000")
	require.Error(t, err)
	require.Contains(t, out, "a parent is a symlink")

	require.NoError(t, os.Symlink(safe, filepath.Join(base, "safe", "copylink")))
	out, err = runCheckScript(t, filepath.Join(base, "safe", "copylink"), "4294967000")
	require.Error(t, err)
	require.Contains(t, out, "not a real directory")

	out, err = runCheckScript(t, filepath.Join(base, "missing"), "4294967000")
	require.Error(t, err)
	require.Contains(t, out, "not a real directory")

	out, err = runCheckScript(t, "relative", "4294967000")
	require.Error(t, err)
	require.Contains(t, out, "not absolute")
}

func fakeJailCommand(t *testing.T, script string) {
	t.Helper()
	orig := jailCommand
	t.Cleanup(func() { jailCommand = orig })
	jailCommand = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", script)
	}
}

func shortGrace(t *testing.T) {
	t.Helper()
	orig := jailHostGrace
	t.Cleanup(func() { jailHostGrace = orig })
	jailHostGrace = 500 * time.Millisecond
}

func TestRunJailCommandStopsAReadThatHangs(t *testing.T) {
	shortGrace(t)
	pidFile := filepath.Join(t.TempDir(), "pid")
	fakeJailCommand(t, "sleep 30 & echo $! > "+pidFile+"; printf start; wait")
	begin := time.Now()
	_, err := runJailCommand("vm", 0, nil, func(r io.Reader) error { _, e := io.ReadAll(r); return e }, "x")
	require.ErrorIs(t, err, errJailTimeout)
	require.Less(t, time.Since(begin), 1800*time.Millisecond, "the read must end at the limit, not only after the 2 s wait delay")
	raw, rerr := os.ReadFile(pidFile)
	require.NoError(t, rerr)
	pid, perr := strconv.Atoi(strings.TrimSpace(string(raw)))
	require.NoError(t, perr)
	require.Eventually(t, func() bool { return syscall.Kill(pid, 0) != nil }, time.Second, 20*time.Millisecond, "the child holding the pipe must be killed with the group")
}

func TestRunJailCommandKillsTheCommandOnAConsumerError(t *testing.T) {
	fakeJailCommand(t, "while :; do printf 'xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx'; done")
	boom := errors.New("bad listing")
	begin := time.Now()
	_, err := runJailCommand("vm", time.Minute, nil, func(r io.Reader) error {
		_, _ = r.Read(make([]byte, 10))
		return boom
	}, "x")
	require.ErrorIs(t, err, boom)
	require.Less(t, time.Since(begin), 10*time.Second)
}

func TestRunJailCommandEndsWhenTheConsumerStopsEarly(t *testing.T) {
	fakeJailCommand(t, "while :; do printf 'xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx'; done")
	begin := time.Now()
	_, err := runJailCommand("vm", time.Minute, nil, func(r io.Reader) error {
		_, _ = r.Read(make([]byte, 10))
		return nil
	}, "x")
	require.Error(t, err, "the writer dies on the closed pipe, which is reported")
	require.Less(t, time.Since(begin), 10*time.Second)
}

func TestRunJailCommandReportsAKilledCommand(t *testing.T) {
	fakeJailCommand(t, "printf 'f 644 1 1.0 1.0 a\\000'; exit 137")
	_, err := runJailCommand("vm", 3*time.Second, nil, func(r io.Reader) error {
		_, e := readListing(r)
		return e
	}, "x")
	require.ErrorIs(t, err, errJailKilled, "a list cut off by a kill is reported as a kill, not as a cut-off list")
	require.ErrorContains(t, err, "time limit of 3s")
}

func TestRunJailCommandCapsStderrAndPassesStdin(t *testing.T) {
	fakeJailCommand(t, "cat; head -c 200000 /dev/zero | tr '\\000' e >&2")
	var got []byte
	stderr, err := runJailCommand("vm", time.Minute, []byte("in"), func(r io.Reader) error {
		var e error
		got, e = io.ReadAll(r)
		return e
	}, "x")
	require.NoError(t, err)
	require.Equal(t, "in", string(got))
	require.LessOrEqual(t, len(stderr), jailStderrLimit)
}

func TestRunJailKeepsTheTimeoutRecognisable(t *testing.T) {
	origShell, origJail := runShellExec, runJailCommand
	t.Cleanup(func() { runShellExec, runJailCommand = origShell, origJail })
	runShellExec = func(string, ...string) ([]byte, error) { return []byte("bubble-jail: ok"), nil }
	runJailCommand = func(string, time.Duration, []byte, func(io.Reader) error, ...string) ([]byte, error) {
		return nil, fmt.Errorf("%w after 2s", errJailTimeout)
	}
	_, err := listCopy(readerFor(testLock(), testJail()))
	require.ErrorIs(t, err, errJailTimeout)
	require.ErrorIs(t, err, errJailFailed)
}

func TestRunJailRemovesLeftoverAndFailedReaders(t *testing.T) {
	origShell, origJail := runShellExec, runJailCommand
	t.Cleanup(func() { runShellExec, runJailCommand = origShell, origJail })
	var removed []string
	runShellExec = func(_ string, args ...string) ([]byte, error) {
		if len(args) > 4 && args[3] == jailRemoveScript {
			removed = append(removed, args[5])
			return nil, nil
		}
		return []byte("bubble-jail: ok"), nil
	}
	var used string
	runJailCommand = func(_ string, _ time.Duration, _ []byte, consume func(io.Reader) error, args ...string) ([]byte, error) {
		for i, a := range args {
			if a == "--name" {
				used = args[i+1]
			}
		}
		return nil, consume(strings.NewReader("end 0\x00"))
	}
	_, err := listCopy(readerFor(testLock(), testJail()))
	require.NoError(t, err)
	require.Equal(t, []string{"label=" + jailLabelKey + "=proj"}, removed, "leftovers are removed first; a reader that ended well needs no removal")
	require.True(t, strings.HasPrefix(used, "bubble-jail-") && len(used) == len("bubble-jail-")+16)

	removed = nil
	runJailCommand = func(_ string, _ time.Duration, _ []byte, _ func(io.Reader) error, args ...string) ([]byte, error) {
		for i, a := range args {
			if a == "--name" {
				used = args[i+1]
			}
		}
		return nil, fmt.Errorf("%w after 1s", errJailTimeout)
	}
	_, err = listCopy(readerFor(testLock(), testJail()))
	require.Error(t, err)
	require.Equal(t, []string{"label=" + jailLabelKey + "=proj", "name=" + used}, removed, "a reader that failed is removed by name")

	first := used
	_, _ = listCopy(readerFor(testLock(), testJail()))
	require.NotEqual(t, first, used, "every reader gets a new name")

	runShellExec = func(_ string, args ...string) ([]byte, error) {
		if len(args) > 4 && args[3] == jailRemoveScript {
			return []byte("nerdctl: broken"), errors.New("exit status 1")
		}
		return []byte("bubble-jail: ok"), nil
	}
	called := false
	runJailCommand = func(string, time.Duration, []byte, func(io.Reader) error, ...string) ([]byte, error) {
		called = true
		return nil, nil
	}
	_, err = listCopy(readerFor(testLock(), testJail()))
	require.Error(t, err)
	require.False(t, called, "no new reader starts while an old one cannot be removed")
}

func TestRunJailNeedsTheProjectsWorkspaceLock(t *testing.T) {
	origShell, origJail := runShellExec, runJailCommand
	t.Cleanup(func() { runShellExec, runJailCommand = origShell, origJail })
	called := false
	runShellExec = func(string, ...string) ([]byte, error) { called = true; return []byte("bubble-jail: ok"), nil }
	runJailCommand = func(string, time.Duration, []byte, func(io.Reader) error, ...string) ([]byte, error) {
		called = true
		return nil, nil
	}
	for _, lock := range []workspaceLock{{}, {sandboxDir: "/other"}} {
		_, err := listCopy(readerFor(lock, testJail()))
		require.ErrorContains(t, err, "workspace lock")
	}
	require.False(t, called, "nothing runs in the VM without the lock")
}

func TestRunJailCommandIgnoresAnOpenOutputAfterSuccess(t *testing.T) {
	orig := outputWaitDelay
	t.Cleanup(func() { outputWaitDelay = orig })
	outputWaitDelay = 200 * time.Millisecond
	fakeJailCommand(t, "printf done; (sleep 3 >&2 &) ; exit 0")
	_, err := runJailCommand("vm", time.Minute, nil, func(r io.Reader) error { _, e := io.ReadAll(r); return e }, "x")
	require.NoError(t, err)
}

func TestRunJailCommandStopsOnAnInterrupt(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	fakeJailCommand(t, "sleep 30 & echo $! > "+pidFile+"; wait")
	go func() {
		for i := 0; i < 500; i++ {
			if raw, _ := os.ReadFile(pidFile); len(raw) > 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
	}()
	begin := time.Now()
	_, err := runJailCommand("vm", time.Minute, nil, func(r io.Reader) error { _, e := io.ReadAll(r); return e }, "x")
	require.ErrorIs(t, err, errJailInterrupted)
	require.Less(t, time.Since(begin), 5*time.Second)
	raw, _ := os.ReadFile(pidFile)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	require.Eventually(t, func() bool { return syscall.Kill(pid, 0) != nil }, time.Second, 20*time.Millisecond)
}

func TestRootRunUserIsRefused(t *testing.T) {
	require.Error(t, refuseRootRunUser("0"))
	require.NoError(t, refuseRootRunUser("1001"))
}

func TestJailSourceCheckScriptRefusesAnACL(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	requireCheckableTemp(t, base)
	dir := filepath.Join(base, "acl", "copy")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	fakeLS(t, filepath.Dir(dir), "+", "")
	out, err := runCheckScript(t, dir, "4294967000")
	require.Error(t, err)
	require.Contains(t, out, "access control list")
}

func TestJailSourceCheckTightensTheVMUsersOwnFolders(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	requireCheckableTemp(t, base)
	home := filepath.Join(base, "home")
	workspace := filepath.Join(home, "workspace")
	repos := filepath.Join(workspace, "proj.repos")
	copyDir := filepath.Join(repos, "r")
	require.NoError(t, os.MkdirAll(copyDir, 0o755))
	for _, d := range []string{home, workspace, repos} {
		require.NoError(t, os.Chmod(d, 0o775))
	}
	require.NoError(t, os.Chmod(copyDir, 0o777))

	out, err := runCheckScriptHome(t, copyDir, "4294967000", home)
	require.NoError(t, err, out)
	require.Equal(t, "bubble-jail: ok", out)
	for _, d := range []string{home, workspace, repos} {
		info, err := os.Stat(d)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o755), info.Mode().Perm(), "%s loses group and other write", d)
	}
	info, err := os.Stat(copyDir)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o777), info.Mode().Perm(), "the copy itself is not changed")

	outside := filepath.Join(base, "outside", "copy")
	require.NoError(t, os.MkdirAll(outside, 0o755))
	require.NoError(t, os.Chmod(filepath.Dir(outside), 0o775))
	out, err = runCheckScriptHome(t, outside, "4294967000", home)
	require.Error(t, err)
	require.Contains(t, out, "writable by its group or by others", "a folder outside the VM user's home is only checked")
	info, err = os.Stat(filepath.Dir(outside))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o775), info.Mode().Perm())
}

func TestCheckJailSourceRefusesAnUncleanGuestHome(t *testing.T) {
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })
	called := false
	runShellExec = func(string, ...string) ([]byte, error) { called = true; return []byte("bubble-jail: ok"), nil }
	for _, home := range []string{"", "rel", "/home/u/", "/home/../u"} {
		j := testJail()
		j.guestHome = home
		require.ErrorContains(t, checkJailSource(j), "home", "%q", home)
	}
	require.False(t, called)
}

func requireCheckableTemp(t *testing.T, base string) {
	t.Helper()
	out, err := runCheckScript(t, base, "4294967000")
	if err == nil && out == "bubble-jail: ok" {
		return
	}
	for _, reason := range []string{"a parent is writable by its group or by others: ", "a parent belongs to the sandbox user: ", "a parent is a symlink: ", "a parent has an access control list: "} {
		if i := strings.Index(out, reason); i >= 0 {
			bad := strings.Fields(out[i+len(reason):])[0]
			if bad != base && strings.HasPrefix(base, bad) {
				t.Skipf("a parent of the temp folder does not pass the check on this machine: %s", out)
			}
		}
	}
	t.Fatalf("the check script failed on a plain temp folder: %v: %s", err, out)
}

func fakeLS(t *testing.T, target, suffix, owner string) {
	t.Helper()
	bin := t.TempDir()
	script := `#!/bin/sh
for last; do :; done
if [ "$last" = "$FAKE_LS_TARGET" ] && [ -n "$FAKE_LS_FAIL" ]; then echo "ls: cannot access" >&2; exit 2; fi
line=$(/bin/ls "$@") || exit $?
if [ "$last" = "$FAKE_LS_TARGET" ]; then
  set -f
  set -- $line
  set +f
  perms=${FAKE_LS_PERMS:-$1}$FAKE_LS_SUFFIX
  owner=${FAKE_LS_OWNER:-$3}
  shift 3
  echo "$perms 1 $owner $*"
else
  echo "$line"
fi
`
	require.NoError(t, os.WriteFile(filepath.Join(bin, "ls"), []byte(script), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_LS_TARGET", target)
	t.Setenv("FAKE_LS_SUFFIX", suffix)
	t.Setenv("FAKE_LS_OWNER", owner)
}

func TestWorkspaceLockTokenIsValidOnlyWhileHeld(t *testing.T) {
	cfg := config.Config{SandboxDir: t.TempDir()}
	var kept workspaceLock
	require.NoError(t, withWorkspaceLock(cfg, func(lock workspaceLock) error {
		require.True(t, lock.heldFor(cfg.SandboxDir))
		require.False(t, lock.heldFor("/other"))
		kept = lock
		return nil
	}))
	require.False(t, kept.heldFor(cfg.SandboxDir), "the token stops working once the lock is released")
	require.False(t, workspaceLock{sandboxDir: cfg.SandboxDir}.heldFor(cfg.SandboxDir), "a token not made by withWorkspaceLock is refused")
}

func TestRunJailUsesTheTokenOfTheLockAlreadyHeld(t *testing.T) {
	origShell, origJail := runShellExec, runJailCommand
	t.Cleanup(func() { runShellExec, runJailCommand = origShell, origJail })
	runShellExec = func(string, ...string) ([]byte, error) { return []byte("bubble-jail: ok"), nil }
	runJailCommand = func(_ string, _ time.Duration, _ []byte, consume func(io.Reader) error, _ ...string) ([]byte, error) {
		return nil, consume(strings.NewReader("end 0\x00"))
	}
	cfg := config.Config{SandboxDir: t.TempDir()}
	j := testJail()
	j.sandboxDir = cfg.SandboxDir
	var kept workspaceLock
	done := make(chan error, 1)
	go func() {
		done <- withWorkspaceLock(cfg, func(lock workspaceLock) error {
			kept = lock
			_, err := listCopy(readerFor(lock, j))
			return err
		})
	}()
	select {
	case err := <-done:
		require.NoError(t, err, "a caller inside the lock reads without locking again")
	case <-time.After(10 * time.Second):
		t.Fatal("reading inside the lock must not wait for the lock")
	}
	_, err := listCopy(readerFor(kept, j))
	require.ErrorContains(t, err, "workspace lock", "a released token is refused")
}

func TestRunJailPassesTheJailsOwnTimeLimit(t *testing.T) {
	origShell, origJail := runShellExec, runJailCommand
	t.Cleanup(func() { runShellExec, runJailCommand = origShell, origJail })
	runShellExec = func(string, ...string) ([]byte, error) { return []byte("bubble-jail: ok"), nil }
	var got time.Duration
	runJailCommand = func(_ string, timeout time.Duration, _ []byte, consume func(io.Reader) error, _ ...string) ([]byte, error) {
		got = timeout
		return nil, consume(strings.NewReader("end 0\x00"))
	}
	j := testJail()
	j.timeout = 1500 * time.Millisecond
	_, err := listCopy(readerFor(testLock(), j))
	require.NoError(t, err)
	require.Equal(t, 2*time.Second, got)
}

func TestNewJailSpecRefusesARootRunUser(t *testing.T) {
	origOut := runShellOutput
	t.Cleanup(func() { runShellOutput = origOut })
	runShellOutput = func(string, ...string) ([]byte, []byte, error) { return []byte("/home/u.guest\n"), nil, nil }
	cfg := config.Config{Name: "proj", SandboxDir: t.TempDir()}
	for ids, wantErr := range map[string]string{"0:0": "root", "00:0": "root", "1001:1001": "", "01001:01002": "", "x:1": "malformed"} {
		require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte(ids+"\n"), 0o644))
		j, err := newJailSpec("bubble-x", cfg, "/home/u.guest/workspace")
		if wantErr != "" {
			require.ErrorContains(t, err, wantErr, ids)
			continue
		}
		require.NoError(t, err, ids)
		require.Equal(t, "/home/u.guest", j.guestHome)
		require.NotContains(t, j.uid, "0100", "IDs are canonical: %s", ids)
	}
}

func TestCanonicalID(t *testing.T) {
	for in, want := range map[string]string{"0": "0", "00": "0", "1001": "1001", "01001": "1001"} {
		got, err := canonicalID(in)
		require.NoError(t, err, in)
		require.Equal(t, want, got, in)
	}
	for _, in := range []string{"", "-1", "x", "1.0", "4294967296"} {
		_, err := canonicalID(in)
		require.Error(t, err, in)
	}
}

func TestRunJailCommandClosesThePipeAtTheLimit(t *testing.T) {
	shortGrace(t)
	orig := outputWaitDelay
	t.Cleanup(func() { outputWaitDelay = orig })
	outputWaitDelay = 10 * time.Second
	pidFile := filepath.Join(t.TempDir(), "pid")
	fakeJailCommand(t, detachedPipeHolder(pidFile, " 2>/dev/null")+"; printf start; wait")
	t.Cleanup(func() {
		if raw, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	begin := time.Now()
	_, err := runJailCommand("vm", 0, nil, func(r io.Reader) error { _, e := io.ReadAll(r); return e }, "x")
	require.ErrorIs(t, err, errJailTimeout)
	require.Less(t, time.Since(begin), 1800*time.Millisecond, "a pipe held by a process outside the group must not keep the read open")
}

func TestRunJailCommandCatchesAnInterruptDuringWait(t *testing.T) {
	orig := outputWaitDelay
	t.Cleanup(func() { outputWaitDelay = orig })
	outputWaitDelay = 700 * time.Millisecond
	pidFile := filepath.Join(t.TempDir(), "pid")
	fakeJailCommand(t, detachedPipeHolder(pidFile, "")+"; printf x; wait")
	t.Cleanup(func() {
		if raw, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	_, err := runJailCommand("vm", time.Minute, nil, func(r io.Reader) error {
		_, _ = r.Read(make([]byte, 1))
		go func() {
			time.Sleep(200 * time.Millisecond)
			_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
		}()
		return errors.New("bad listing")
	}, "x")
	require.ErrorIs(t, err, errJailInterrupted, "a Ctrl-C that arrives while bubble waits for the reader is not dropped")
}

func TestRunJailPrefersTheConnectionErrorOverACutOffList(t *testing.T) {
	origShell := runShellExec
	t.Cleanup(func() { runShellExec = origShell })
	runShellExec = func(string, ...string) ([]byte, error) { return []byte("bubble-jail: ok"), nil }
	fakeJailCommand(t, "printf 'f 644 1 1.0 1.0 a\\000'; echo 'ssh: connection lost' >&2; exit 255")
	_, err := listCopy(readerFor(testLock(), testJail()))
	require.ErrorIs(t, err, errJailFailed)
	require.ErrorContains(t, err, "connection lost")
	require.NotContains(t, err.Error(), "cut off")

	fakeJailCommand(t, "printf 'f 644 1 1.0 1.0 a\\000'; exit 0")
	_, err = listCopy(readerFor(testLock(), testJail()))
	require.ErrorContains(t, err, "cut off", "a list that ends early with a clean exit is still a cut-off list")
}

func TestJailSourceCheckScriptChecksAllParentsBeforeChangingAny(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	requireCheckableTemp(t, base)
	home := filepath.Join(base, "h")
	real := filepath.Join(home, "real")
	ws := filepath.Join(real, "ws")
	require.NoError(t, os.MkdirAll(filepath.Join(ws, "copy"), 0o755))
	require.NoError(t, os.Chmod(ws, 0o775))
	require.NoError(t, os.Symlink(real, filepath.Join(home, "lnk")))
	out, err := runCheckScriptHome(t, filepath.Join(home, "lnk", "ws", "copy"), "4294967000", home)
	require.Error(t, err)
	require.Contains(t, out, "a parent is a symlink")
	info, err := os.Stat(ws)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o775), info.Mode().Perm(), "nothing is changed when a parent higher up is a symlink")
}

func TestJailSourceCheckScriptOnlyTightensInsideTheHome(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	requireCheckableTemp(t, base)
	home := filepath.Join(base, "u")
	require.NoError(t, os.MkdirAll(home, 0o755))
	sibling := filepath.Join(base, "u2", "ws")
	require.NoError(t, os.MkdirAll(filepath.Join(sibling, "copy"), 0o755))
	require.NoError(t, os.Chmod(sibling, 0o775))
	out, err := runCheckScriptHome(t, filepath.Join(sibling, "copy"), "4294967000", home)
	require.Error(t, err)
	require.Contains(t, out, "writable by its group or by others")
	info, err := os.Stat(sibling)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o775), info.Mode().Perm(), "a folder beside the home that shares its prefix is not changed")
}

func TestJailSourceCheckScriptLeavesFoldersOfOtherOwnersAlone(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	requireCheckableTemp(t, base)
	home := filepath.Join(base, "home")
	ws := filepath.Join(home, "ws")
	require.NoError(t, os.MkdirAll(filepath.Join(ws, "copy"), 0o755))
	require.NoError(t, os.Chmod(ws, 0o775))
	fakeLS(t, ws, "", "4242")
	out, err := runCheckScriptHome(t, filepath.Join(ws, "copy"), "4294967000", home)
	require.Error(t, err)
	require.Contains(t, out, "writable by its group or by others")
	info, err := os.Stat(ws)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o775), info.Mode().Perm(), "a folder the VM user does not own is only checked")
}

func runRemoveScript(t *testing.T, behaviour string) (string, error) {
	t.Helper()
	bin := t.TempDir()
	state := t.TempDir()
	fake := `#!/bin/sh
state=` + state + `
echo "$*" >> $state/calls
case "$1" in
  ps)
    n=$(cat $state/ps 2>/dev/null || echo 0); echo $((n+1)) > $state/ps
    case "$BEHAVIOUR" in
      ps-fails) exit 1 ;;
      none) exit 0 ;;
      gone-later) [ "$n" -lt 2 ] && echo abc; exit 0 ;;
      *) echo abc; exit 0 ;;
    esac ;;
  rm)
    case "$BEHAVIOUR" in
      rm-ok) exit 0 ;;
      *) echo "rm: container is being removed" >&2; exit 1 ;;
    esac ;;
esac
`
	require.NoError(t, os.WriteFile(filepath.Join(bin, "nerdctl"), []byte(fake), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(bin, "sleep"), []byte("#!/bin/sh\nexit 0\n"), 0o755))
	cmd := exec.Command("sh", "-c", jailRemoveScript, "jail-rm", "label=bubble.jail=proj")
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "BEHAVIOUR="+behaviour)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func TestJailRemoveScript(t *testing.T) {
	_, err := runRemoveScript(t, "none")
	require.NoError(t, err, "nothing to remove")
	_, err = runRemoveScript(t, "rm-ok")
	require.NoError(t, err)
	_, err = runRemoveScript(t, "gone-later")
	require.NoError(t, err, "a reader that removed itself while rm failed counts as removed")
	out, err := runRemoveScript(t, "stuck")
	require.Error(t, err, "a reader that stays is a failure")
	require.Contains(t, out, "container is being removed", "the failure keeps nerdctl's own message")
	_, err = runRemoveScript(t, "ps-fails")
	require.Error(t, err)
}

func detachedPipeHolder(pidFile, redirect string) string {
	ready := pidFile + ".ready"
	return "perl -MPOSIX -e 'POSIX::setsid() or die; open(my $f, \">\", $ARGV[0]) or die; close $f; sleep 30' " + ready + redirect + " & echo $! > " + pidFile + "; while [ ! -e " + ready + " ]; do sleep 0.01; done"
}

func TestJailSourceCheckScriptRefusesAnOddModeOrAFailedLs(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	requireCheckableTemp(t, base)
	dir := filepath.Join(base, "p", "copy")
	require.NoError(t, os.MkdirAll(dir, 0o755))

	fakeLS(t, filepath.Dir(dir), "", "")
	t.Setenv("FAKE_LS_PERMS", "lrwxr-xr-x")
	out, err := runCheckScript(t, dir, "4294967000")
	require.Error(t, err)
	require.Contains(t, out, "cannot read the mode of a parent")

	t.Setenv("FAKE_LS_PERMS", "")
	t.Setenv("FAKE_LS_FAIL", "1")
	out, err = runCheckScript(t, dir, "4294967000")
	require.Error(t, err)
	require.Contains(t, out, "cannot inspect a parent")
}

func TestCheckJailSourceNeedsTheExactOkAnswer(t *testing.T) {
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })
	for _, answer := range []string{"", "ok", "token", "bubble-jail: okay", "bubble-jail: ok later"} {
		runShellExec = func(string, ...string) ([]byte, error) { return []byte(answer), nil }
		require.Error(t, checkJailSource(testJail()), "%q", answer)
	}
	runShellExec = func(string, ...string) ([]byte, error) { return []byte("bubble-jail: ok\n"), nil }
	require.NoError(t, checkJailSource(testJail()))
}
