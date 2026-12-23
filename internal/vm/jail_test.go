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
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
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

func testLock() workspaceLock { return workspaceLock{sandboxDir: "/sb"} }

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
	_, err := listCopy(testLock(), testJail())
	require.ErrorContains(t, err, "cut off before its end marker")

	runJailCommand = func(_ string, _ time.Duration, _ []byte, consume func(io.Reader) error, _ ...string) ([]byte, error) {
		require.NoError(t, consume(strings.NewReader("f 644 1 1.0 1.0 a\x00end 0\x00")))
		return []byte("image not found\x1b[31m"), errors.New("exit status 1")
	}
	_, err = listCopy(testLock(), testJail())
	require.ErrorIs(t, err, errJailFailed)
	require.ErrorContains(t, err, "image not found")
	require.NotContains(t, err.Error(), "\x1b")

	runJailCommand = func(_ string, _ time.Duration, _ []byte, consume func(io.Reader) error, _ ...string) ([]byte, error) {
		return nil, consume(strings.NewReader("f 644 1 1.0 1.0 a\x00end 0\x00"))
	}
	entries, err := listCopy(testLock(), testJail())
	require.NoError(t, err)
	require.Equal(t, []listEntry{{kind: 'f', mode: 0o644, size: 1, mtime: fileTime{sec: 1}, ctime: fileTime{sec: 1}, name: "a"}}, entries)

	runShellExec = func(string, ...string) ([]byte, error) {
		return []byte("bubble-jail: not a real directory: /x"), errors.New("exit status 3")
	}
	called := false
	runJailCommand = func(string, time.Duration, []byte, func(io.Reader) error, ...string) ([]byte, error) {
		called = true
		return nil, nil
	}
	_, err = listCopy(testLock(), testJail())
	require.ErrorContains(t, err, "not a real directory")
	require.False(t, called, "nothing is read when the source check fails")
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
	if out, _ := runCheckScript(t, base, "4294967000"); out != "bubble-jail: ok" {
		t.Skipf("the temp folder's parents do not pass the check on this machine: %s", out)
	}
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
	require.Contains(t, out, "a parent is not a real directory")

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
		_, e := parseListing(r, maxListEntries, maxListNameBytes)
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
	_, err := listCopy(testLock(), testJail())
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
	_, err := listCopy(testLock(), testJail())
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
	_, err = listCopy(testLock(), testJail())
	require.Error(t, err)
	require.Equal(t, []string{"label=" + jailLabelKey + "=proj", "name=" + used}, removed, "a reader that failed is removed by name")

	first := used
	_, _ = listCopy(testLock(), testJail())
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
	_, err = listCopy(testLock(), testJail())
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
		_, err := listCopy(lock, testJail())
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
		time.Sleep(300 * time.Millisecond)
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
	if out, _ := runCheckScript(t, base, "4294967000"); out != "bubble-jail: ok" {
		t.Skipf("the temp folder's parents do not pass the check on this machine: %s", out)
	}
	dir := filepath.Join(base, "acl", "copy")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	if out, err := exec.Command("chmod", "+a", "everyone allow add_file", filepath.Dir(dir)).CombinedOutput(); err != nil {
		t.Skipf("cannot set an ACL here: %s", out)
	}
	if info, _ := exec.Command("ls", "-ldn", filepath.Dir(dir)).Output(); !strings.Contains(strings.Fields(string(info))[0], "+") {
		t.Skipf("ls does not mark the ACL here: %s", info)
	}
	out, err := runCheckScript(t, dir, "4294967000")
	require.Error(t, err)
	require.Contains(t, out, "access control list")
}

func TestJailSourceCheckTightensTheVMUsersOwnFolders(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	if out, _ := runCheckScript(t, base, "4294967000"); out != "bubble-jail: ok" {
		t.Skipf("the temp folder's parents do not pass the check on this machine: %s", out)
	}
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
