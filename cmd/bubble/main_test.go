package main

import (
	"errors"
	"os"
	"testing"

	"bubble/internal/subprocess"

	"github.com/stretchr/testify/require"
)

func TestExitCodeForError_NilReturnsZero(t *testing.T) {
	require.Equal(t, 0, exitCodeForError(nil))
}

func TestExitCodeForError_SilentExitErrorReturnsCodeAndPrintsNothing(t *testing.T) {
	origStderr := os.Stderr
	r, w, err := os.Pipe()
	require.NoError(t, err)
	os.Stderr = w
	t.Cleanup(func() { os.Stderr = origStderr })

	code := exitCodeForError(&subprocess.SilentExitError{Code: 42})
	require.NoError(t, w.Close())

	buf := make([]byte, 1024)
	n, _ := r.Read(buf)

	require.Equal(t, 42, code)
	require.Equal(t, 0, n, "SilentExitError must print nothing to stderr")
}

// TestExitCodeForError_NegativeSilentExitCodeIsClampedWithWarning proves
// WR-04: exec.ExitError.ExitCode() returns -1 when a process was terminated
// by a signal. Passing that straight to os.Exit would truncate/mask the
// visible process exit status with no indication of what happened, so a
// negative SilentExitError.Code must be clamped to a stable, meaningful
// exit code with a warning printed to stderr.
func TestExitCodeForError_NegativeSilentExitCodeIsClampedWithWarning(t *testing.T) {
	origStderr := os.Stderr
	r, w, err := os.Pipe()
	require.NoError(t, err)
	os.Stderr = w
	t.Cleanup(func() { os.Stderr = origStderr })

	code := exitCodeForError(&subprocess.SilentExitError{Code: -1})
	require.NoError(t, w.Close())

	buf := make([]byte, 1024)
	n, _ := r.Read(buf)
	output := string(buf[:n])

	require.Equal(t, 1, code)
	require.Contains(t, output, "terminated by a signal")
}

func TestExitCodeForError_GenericErrorReturnsOneAndPrints(t *testing.T) {
	origStderr := os.Stderr
	r, w, err := os.Pipe()
	require.NoError(t, err)
	os.Stderr = w
	t.Cleanup(func() { os.Stderr = origStderr })

	code := exitCodeForError(errors.New("boom"))
	require.NoError(t, w.Close())

	buf := make([]byte, 1024)
	n, _ := r.Read(buf)
	output := string(buf[:n])

	require.Equal(t, 1, code)
	require.Contains(t, output, "boom")
}
