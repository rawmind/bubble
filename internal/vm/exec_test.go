package vm

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRunStreaming(t *testing.T) {
	var sink bytes.Buffer
	cmd := exec.Command("sh", "-c", "printf out; printf err 1>&2")
	out, err := runStreaming(cmd, &sink)
	require.NoError(t, err)
	require.Contains(t, string(out), "out")
	require.Contains(t, string(out), "err")
	require.Contains(t, sink.String(), "out")
	require.Contains(t, sink.String(), "err")
	require.Equal(t, sink.String(), string(out))
}

func stageFakeLimactl(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "limactl")
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestRunShellOutput_SeparatesStreams(t *testing.T) {
	stageFakeLimactl(t, "printf 'bubble-ws: populated\\n'\nprintf 'WARN[0000] limactl noise\\n' 1>&2")

	stdout, stderr, err := runShellOutput("bubble-x-abc", "sudo", "sh", "-c", "true")
	require.NoError(t, err)
	require.Equal(t, "bubble-ws: populated\n", string(stdout),
		"a parser reading this seam must never see a byte the guest wrote to stderr")
	require.Contains(t, string(stderr), "WARN[0000]",
		"the diagnostic must still be captured so a wrapped error is no less informative")
}

func TestRunShellOutput_NonZeroExitReturnsStderrSeparately(t *testing.T) {
	stageFakeLimactl(t, "printf 'partial\\n'\nprintf 'boom\\n' 1>&2\nexit 4")

	stdout, stderr, err := runShellOutput("bubble-x-abc", "sh", "-c", "false")
	require.Error(t, err)
	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr)
	require.Equal(t, 4, exitErr.ExitCode())
	require.Equal(t, "partial\n", string(stdout))
	require.Equal(t, "boom\n", string(stderr))
}

func TestRunShellOutput_PassesLimaShellArgv(t *testing.T) {
	stageFakeLimactl(t, `printf '%s\n' "$*"`)

	stdout, _, err := runShellOutput("bubble-x-abc", "sudo", "cat", "/tmp/f")
	require.NoError(t, err)
	require.Equal(t, "shell bubble-x-abc -- sudo cat /tmp/f\n", string(stdout))
}

func routeShellOutputToShellExec(t *testing.T) {
	t.Helper()
	orig := runShellOutput
	t.Cleanup(func() { runShellOutput = orig })
	runShellOutput = func(name string, args ...string) ([]byte, []byte, error) {
		out, err := runShellExec(name, args...)
		return out, nil, err
	}
}

func TestRunShellExec_StillCarriesNoStdin(t *testing.T) {
	stageFakeLimactl(t, `printf 'stdin:'; cat`)

	out, err := runShellExec("bubble-x-abc", "sudo", "cat")
	require.NoError(t, err)
	require.Equal(t, "stdin:", string(out),
		"the stdin seam is a third sibling, not a replacement: runShellExec must keep handing the child an empty standard input, so no caller acquires a payload channel by accident")
}

func TestRunStreaming_NilSink(t *testing.T) {
	cmd := exec.Command("sh", "-c", "printf captured")
	out, err := runStreaming(cmd, nil)
	require.NoError(t, err)
	require.Equal(t, "captured", string(out))
}

func TestRunStreaming_NonZeroExitReturnsTranscript(t *testing.T) {
	var sink bytes.Buffer
	cmd := exec.Command("sh", "-c", "printf boom 1>&2; exit 3")
	out, err := runStreaming(cmd, &sink)
	require.Error(t, err)
	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr)
	require.Equal(t, 3, exitErr.ExitCode())
	require.Contains(t, string(out), "boom")
}

func TestBuildLimaShellCmd_ArgvNoDeadline(t *testing.T) {
	cmd := buildLimaShellCmd("vm0", "sudo", "nerdctl", "compose", "logs", "-f")
	require.Equal(t,
		[]string{"limactl", "shell", "vm0", "--", "sudo", "nerdctl", "compose", "logs", "-f"},
		cmd.Args,
		"the streaming seam must build a discrete-argv limactl shell command (never sh -c)")
	require.Nil(t, cmd.Cancel,
		"the streaming seam must impose no deadline — follow-mode is unbounded (Pitfall 1)")
}
