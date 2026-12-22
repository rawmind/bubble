package vm

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func testJail() jailSpec {
	return jailSpec{
		vmName:  "bubble-x",
		image:   "bubble-agent",
		label:   "proj",
		uid:     "1001",
		gid:     "1002",
		source:  "/home/u.guest/workspace",
		timeout: 90 * time.Second,
	}
}

func TestJailArgsConfineTheRead(t *testing.T) {
	args := testJail().args(false, "find .")
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"sudo nerdctl run --rm --pull never",
		"--runtime " + sandboxRuntime,
		"--read-only",
		"--network none",
		"--cap-drop ALL",
		"--security-opt=" + sandboxSecurityOpt,
		"--user 1001:1002",
		"--label " + exportLabelKey + "=proj",
		"--mount type=bind,src=/home/u.guest/workspace,dst=/w,ro",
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

	withStdin := testJail().args(true, "tar")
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
	require.Equal(t, []string{"bubble-x", "sudo", "sh", "-c", jailSourceCheckScript, "jail-check", "/home/u.guest/workspace", "1001", "1002"}, got)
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

	runJailCommand = func(_ string, _ []byte, consume func(io.Reader) error, _ ...string) ([]byte, error) {
		return nil, consume(strings.NewReader("f 644 1 1.0 1.0 a\x00"))
	}
	_, err := listCopy(testJail())
	require.ErrorContains(t, err, "cut off before its end marker")

	runJailCommand = func(_ string, _ []byte, consume func(io.Reader) error, _ ...string) ([]byte, error) {
		require.NoError(t, consume(strings.NewReader("f 644 1 1.0 1.0 a\x00end 0\x00")))
		return []byte("image not found\x1b[31m"), errors.New("exit status 1")
	}
	_, err = listCopy(testJail())
	require.ErrorIs(t, err, errJailFailed)
	require.ErrorContains(t, err, "image not found")
	require.NotContains(t, err.Error(), "\x1b")

	runJailCommand = func(_ string, _ []byte, consume func(io.Reader) error, _ ...string) ([]byte, error) {
		return nil, consume(strings.NewReader("f 644 1 1.0 1.0 a\x00end 0\x00"))
	}
	entries, err := listCopy(testJail())
	require.NoError(t, err)
	require.Equal(t, []listEntry{{kind: 'f', mode: 0o644, size: 1, mtime: fileTime{sec: 1}, ctime: fileTime{sec: 1}, name: "a"}}, entries)

	runShellExec = func(string, ...string) ([]byte, error) {
		return []byte("bubble-jail: not a real directory: /x"), errors.New("exit status 3")
	}
	called := false
	runJailCommand = func(string, []byte, func(io.Reader) error, ...string) ([]byte, error) {
		called = true
		return nil, nil
	}
	_, err = listCopy(testJail())
	require.ErrorContains(t, err, "not a real directory")
	require.False(t, called, "nothing is read when the source check fails")
}
