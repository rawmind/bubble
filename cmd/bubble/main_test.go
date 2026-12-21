package main

import (
	"errors"
	"fmt"
	"os"
	"syscall"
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

func TestExitCodeForError_NegativeSilentExitCodeIsABubbleFailureWithWarning(t *testing.T) {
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

	require.Equal(t, 125, code)
	require.Contains(t, output, "terminated by a signal")
}

func TestExitCodeForError_GenericErrorIsABubbleFailureAndPrints(t *testing.T) {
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

	require.Equal(t, 125, code)
	require.Contains(t, output, "boom")
}

func TestExitCodeForError_InterruptsFollowTheShellConvention(t *testing.T) {
	origStderr := os.Stderr
	t.Cleanup(func() { os.Stderr = origStderr })
	for sig, want := range map[syscall.Signal]int{syscall.SIGINT: 130, syscall.SIGTERM: 143, syscall.SIGHUP: 129} {
		r, w, err := os.Pipe()
		require.NoError(t, err)
		os.Stderr = w
		code := exitCodeForError(fmt.Errorf("context: %w", &subprocess.InterruptedError{Signal: sig, Err: errors.New("bubble: error: interrupted")}))
		require.NoError(t, w.Close())
		buf := make([]byte, 1024)
		n, _ := r.Read(buf)
		require.Equal(t, want, code, sig.String())
		require.Contains(t, string(buf[:n]), "interrupted")
	}
}
