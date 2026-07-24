package vm

import (
	"bytes"
	"os/exec"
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
