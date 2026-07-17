package vm

import (
	"errors"
	"io"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEnterShell_SuccessPassesThroughStdIO(t *testing.T) {
	orig := runContainerShell
	t.Cleanup(func() { runContainerShell = orig })

	called := false
	runContainerShell = func(name string, stdin io.Reader, stdout, stderr io.Writer) error {
		called = true
		require.Equal(t, "bubble-testshell-0000000000000000", name)
		require.Equal(t, os.Stdin, stdin)
		require.Equal(t, os.Stdout, stdout)
		require.Equal(t, os.Stderr, stderr)
		return nil
	}

	err := EnterShell("bubble-testshell-0000000000000000")
	require.NoError(t, err)
	require.True(t, called)
}

func TestEnterShell_WrapsExitError(t *testing.T) {
	orig := runContainerShell
	t.Cleanup(func() { runContainerShell = orig })

	runContainerShell = func(name string, stdin io.Reader, stdout, stderr io.Writer) error {
		return fakeExitError(7)
	}

	err := EnterShell("bubble-testshell-0000000000000000")
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to enter container shell")
	require.Contains(t, err.Error(), "exit code 7")
}

func TestEnterShell_WrapsNonExitError(t *testing.T) {
	orig := runContainerShell
	t.Cleanup(func() { runContainerShell = orig })

	runContainerShell = func(name string, stdin io.Reader, stdout, stderr io.Writer) error {
		return errors.New("exec boom")
	}

	err := EnterShell("bubble-testshell-0000000000000000")
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to enter container shell")
	require.Contains(t, err.Error(), "exec boom")
}
