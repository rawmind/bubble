package vm

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// withRunListOverride swaps runList for the duration of a test and restores
// the original afterwards, so tests can run in any order/parallel without
// leaking state (mirrors internal/preflight/preflight_test.go's
// withOverrides).
func withRunListOverride(t *testing.T, rl func(string) ([]byte, error)) {
	t.Helper()

	orig := runList
	t.Cleanup(func() {
		runList = orig
	})
	runList = rl
}

func TestDetectState_NotFoundStderrYieldsNonexistent(t *testing.T) {
	withRunListOverride(t, func(string) ([]byte, error) {
		_, err := exec.Command("sh", "-c", `echo 'level=fatal msg="unmatched instances"' 1>&2; exit 1`).Output()
		return nil, err
	})

	state, status, err := detectState("bubble-project-abc123")
	require.NoError(t, err)
	require.Equal(t, stateNonexistent, state)
	require.Empty(t, status)
}

func TestDetectState_OtherSubprocessFailureRoutesThroughWrapExitError(t *testing.T) {
	withRunListOverride(t, func(string) ([]byte, error) {
		_, err := exec.Command("sh", "-c", "echo permission denied 1>&2; exit 1").Output()
		return nil, err
	})

	_, _, err := detectState("bubble-project-abc123")
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "Failed to query VM state"), "got: %s", err.Error())
	require.NotContains(t, err.Error(), "nonexistent")
}

func TestDetectState_RunningStatusYieldsStateRunning(t *testing.T) {
	withRunListOverride(t, func(string) ([]byte, error) {
		return []byte(`{"name":"bubble-x-abc","status":"Running"}`), nil
	})

	state, status, err := detectState("bubble-x-abc")
	require.NoError(t, err)
	require.Equal(t, stateRunning, state)
	require.Equal(t, "Running", status)
}

func TestDetectState_StoppedStatusYieldsStateStopped(t *testing.T) {
	withRunListOverride(t, func(string) ([]byte, error) {
		return []byte(`{"name":"bubble-x-abc","status":"Stopped"}`), nil
	})

	state, status, err := detectState("bubble-x-abc")
	require.NoError(t, err)
	require.Equal(t, stateStopped, state)
	require.Equal(t, "Stopped", status)
}

func TestDetectState_UnrecognizedStatusYieldsStateUnexpected(t *testing.T) {
	withRunListOverride(t, func(string) ([]byte, error) {
		return []byte(`{"name":"bubble-x-abc","status":"Broken"}`), nil
	})

	state, status, err := detectState("bubble-x-abc")
	require.NoError(t, err)
	require.Equal(t, stateUnexpected, state, "an unrecognized status must never be silently coerced into stopped or running")
	require.Equal(t, "Broken", status)
}

func TestDetectState_EmptyOrNonJSONStdoutYieldsParseError(t *testing.T) {
	tests := []struct {
		name   string
		stdout string
	}{
		{name: "empty stdout", stdout: ""},
		{name: "non-JSON stdout", stdout: "not json"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			withRunListOverride(t, func(string) ([]byte, error) {
				return []byte(tt.stdout), nil
			})

			_, _, err := detectState("bubble-x-abc")
			require.Error(t, err)
			require.True(t, strings.Contains(err.Error(), "could not parse limactl list output"), "got: %s", err.Error())
		})
	}
}
