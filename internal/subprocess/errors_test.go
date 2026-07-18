package subprocess

import (
	"errors"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWrapExitError_Nil(t *testing.T) {
	require.NoError(t, WrapExitError("some context", nil), "WrapExitError(ctx, nil) must return nil")
}

func TestWrapExitError_ExitErrorWithStderr(t *testing.T) {
	_, err := exec.Command("sh", "-c", "echo boom 1>&2; exit 1").Output()
	require.Error(t, err)

	var exitErr *exec.ExitError
	require.True(t, errors.As(err, &exitErr), "test setup: expected *exec.ExitError")

	wrapped := WrapExitError("some context", err)
	require.EqualError(t, wrapped, "bubble: error: some context: boom (exit code 1)")
}

func TestWrapExitError_ExitErrorWithEmptyStderrFallsBackToUnderlyingMessage(t *testing.T) {
	_, err := exec.Command("sh", "-c", "exit 3").Output()
	require.Error(t, err)

	var exitErr *exec.ExitError
	require.True(t, errors.As(err, &exitErr), "test setup: expected *exec.ExitError")

	wrapped := WrapExitError("some context", err)
	require.EqualError(t, wrapped, "bubble: error: some context: exit status 3 (exit code 3)")
}

func TestWrapExitError_NonExitErrorPreservesUnwrap(t *testing.T) {
	_, err := exec.Command("this-binary-does-not-exist-anywhere").Output()
	require.Error(t, err)

	var exitErr *exec.ExitError
	require.False(t, errors.As(err, &exitErr), "test setup: expected a non-ExitError failure (binary not found)")

	wrapped := WrapExitError("some context", err)
	require.ErrorIs(t, wrapped, err, "wrapped error must unwrap (errors.Is) to the original error")

	var execErr *exec.Error
	require.True(t, errors.As(wrapped, &execErr), "wrapped error must unwrap (errors.As) to the original *exec.Error")
}

func TestSilentExitError_ErrorMessageContainsCode(t *testing.T) {
	err := &SilentExitError{Code: 7}
	require.Contains(t, err.Error(), "7")
}

func TestSilentExitError_ImplementsError(t *testing.T) {
	var err error = &SilentExitError{Code: 1}
	require.Error(t, err)
}
