package preflight

import (
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// withOverrides swaps lookPath/runVersion for the duration of a test and
// restores the originals afterwards, so tests can run in any order/parallel
// without leaking state.
func withOverrides(t *testing.T, lp func(string) (string, error), rv func(string) ([]byte, error)) {
	t.Helper()

	origLookPath := lookPath
	origRunVersion := runVersion
	t.Cleanup(func() {
		lookPath = origLookPath
		runVersion = origRunVersion
	})

	if lp != nil {
		lookPath = lp
	}
	if rv != nil {
		runVersion = rv
	}
}

func TestCheck_LookPathFailureYieldsExactERR01Message(t *testing.T) {
	withOverrides(t, func(string) (string, error) {
		return "", errors.New("exec: \"limactl\": executable file not found in $PATH")
	}, nil)

	err := Check()
	require.EqualError(t, err, "bubble: error: limactl not found — install Lima with `brew install lima`")
}

func TestCheck_RunVersionSubprocessErrorRoutesThroughWrapExitError(t *testing.T) {
	withOverrides(t, func(string) (string, error) {
		return "/usr/local/bin/limactl", nil
	}, func(string) ([]byte, error) {
		_, err := exec.Command("sh", "-c", "echo boom 1>&2; exit 1").Output()
		return nil, err
	})

	err := Check()
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "Failed to check limactl version"), "got: %s", err.Error())
	require.True(t, strings.Contains(err.Error(), "boom"), "got: %s", err.Error())
}

func TestCheck_MalformedVersionOutputYieldsParseError(t *testing.T) {
	withOverrides(t, func(string) (string, error) {
		return "/usr/local/bin/limactl", nil
	}, func(string) ([]byte, error) {
		return []byte("garbage, not a version"), nil
	})

	err := Check()
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "could not parse limactl version output"), "got: %s", err.Error())
}

func TestCheck_BelowMinimumVersionYieldsFoundAndMinimumMessage(t *testing.T) {
	withOverrides(t, func(string) (string, error) {
		return "/usr/local/bin/limactl", nil
	}, func(string) ([]byte, error) {
		return []byte("limactl version 0.20.0\n"), nil
	})

	err := Check()
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "0.20.0"), "got: %s", err.Error())
	require.True(t, strings.Contains(err.Error(), ">= 0.21.0"), "got: %s", err.Error())
}

func TestCheck_AboveMinimumVersionYieldsNil(t *testing.T) {
	withOverrides(t, func(string) (string, error) {
		return "/usr/local/bin/limactl", nil
	}, func(string) ([]byte, error) {
		return []byte("limactl version 2.1.4\n"), nil
	})

	require.NoError(t, Check())
}

func TestCheck_Integration_RealLimactl(t *testing.T) {
	if _, err := exec.LookPath("limactl"); err != nil {
		t.Skip("limactl not installed on this machine — skipping integration test")
	}

	require.NoError(t, Check(), "expected the real, un-overridden Check() to pass against the installed Lima")
}
