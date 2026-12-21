package subprocess

import (
	"errors"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWrapExitError_Nil(t *testing.T) {
	require.NoError(t, WrapExitError("some context", nil, nil), "WrapExitError(ctx, nil, nil) must return nil")
}

func TestWrapExitError_ExitErrorWithStderr(t *testing.T) {
	_, err := exec.Command("sh", "-c", "echo boom 1>&2; exit 1").Output()
	require.Error(t, err)

	var exitErr *exec.ExitError
	require.True(t, errors.As(err, &exitErr), "test setup: expected *exec.ExitError")

	wrapped := WrapExitError("some context", nil, err)
	require.EqualError(t, wrapped, "bubble: error: some context: boom (exit code 1)")
}

func TestWrapExitError_ExitErrorWithEmptyStderrFallsBackToUnderlyingMessage(t *testing.T) {
	_, err := exec.Command("sh", "-c", "exit 3").Output()
	require.Error(t, err)

	var exitErr *exec.ExitError
	require.True(t, errors.As(err, &exitErr), "test setup: expected *exec.ExitError")

	wrapped := WrapExitError("some context", nil, err)
	require.EqualError(t, wrapped, "bubble: error: some context: exit status 3 (exit code 3)")
}

func TestWrapExitError_CombinedOutputTakesPrecedenceOverEmptyStderr(t *testing.T) {

	out, err := exec.Command("sh", "-c", "echo boom; exit 1").CombinedOutput()
	require.Error(t, err)

	var exitErr *exec.ExitError
	require.True(t, errors.As(err, &exitErr), "test setup: expected *exec.ExitError")
	require.Empty(t, exitErr.Stderr, "test setup: CombinedOutput() must never populate Stderr")

	wrapped := WrapExitError("some context", out, err)
	require.EqualError(t, wrapped, "bubble: error: some context: boom (exit code 1)")
}

func TestWrapExitError_NonExitErrorPreservesUnwrap(t *testing.T) {
	_, err := exec.Command("this-binary-does-not-exist-anywhere").Output()
	require.Error(t, err)

	var exitErr *exec.ExitError
	require.False(t, errors.As(err, &exitErr), "test setup: expected a non-ExitError failure (binary not found)")

	wrapped := WrapExitError("some context", nil, err)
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

func TestExitCodeOf_ACommandKilledByASignal(t *testing.T) {
	err := exec.Command("sh", "-c", "kill -TERM $$").Run()
	exitErr, ok := errors.AsType[*exec.ExitError](err)
	require.True(t, ok)
	require.Equal(t, 143, ExitCodeOf(exitErr))

	err = exec.Command("sh", "-c", "exit 7").Run()
	exitErr, ok = errors.AsType[*exec.ExitError](err)
	require.True(t, ok)
	require.Equal(t, 7, ExitCodeOf(exitErr))
}
