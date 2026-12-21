package vm

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
)

func TestInspectInstance_RunningReadsTopLevelSizing(t *testing.T) {
	withRunListOverride(t, func(string) ([]byte, error) {
		return []byte(`{"name":"bubble-shared","status":"Running","cpus":12,"memory":34788605952,"disk":64424509440,"config":{"cpus":4,"memory":"9999MiB","disk":"10GiB"}}`), nil
	})

	inst, err := InspectInstance("bubble-shared")
	require.NoError(t, err)
	require.Equal(t, "running", inst.State)
	require.Equal(t, "12", inst.CPUs)
	require.Equal(t, "32.4 GiB", inst.Memory)
	require.Equal(t, "60.0 GiB", inst.Disk)
}

func TestInspectInstance_StoppedReadsNestedConfigSizing(t *testing.T) {
	withRunListOverride(t, func(string) ([]byte, error) {
		return []byte(`{"name":"bubble-shared","status":"Stopped","cpus":0,"memory":0,"disk":0,"config":{"cpus":12,"memory":"33177MiB","disk":"60GiB"}}`), nil
	})

	inst, err := InspectInstance("bubble-shared")
	require.NoError(t, err)
	require.Equal(t, "stopped", inst.State)
	require.Equal(t, "12", inst.CPUs)
	require.Equal(t, "33177MiB", inst.Memory)
	require.Equal(t, "60GiB", inst.Disk)
}

func TestInspectInstance_NonexistentNeverErrors(t *testing.T) {
	withRunListOverride(t, func(string) ([]byte, error) {
		_, err := exec.Command("sh", "-c", `echo 'level=fatal msg="unmatched instances"' 1>&2; exit 1`).Output()
		return nil, err
	})

	inst, err := InspectInstance("bubble-missing-abc123")
	require.NoError(t, err)
	require.Equal(t, "nonexistent", inst.State)
}

func TestInspectInstance_OtherSubprocessFailureErrors(t *testing.T) {
	withRunListOverride(t, func(string) ([]byte, error) {
		_, err := exec.Command("sh", "-c", "echo permission denied 1>&2; exit 1").Output()
		return nil, err
	})

	_, err := InspectInstance("bubble-x-abc")
	require.Error(t, err)
}

func stubSessionContainerExec(t *testing.T, idOut []byte, logCalls *[][]string) {
	t.Helper()
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })
	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "nerdctl ps"):
			return idOut, nil
		case strings.Contains(joined, "nerdctl logs"):
			if logCalls == nil {
				t.Fatalf("the log command must not be issued: %v", args)
			}
			*logCalls = append(*logCalls, args)
			return []byte("body of " + args[len(args)-1] + "\n"), nil
		}
		t.Fatalf("unexpected runShellExec args: %v", args)
		return nil, nil
	}
}

func TestSessionContainerLogs_ReturnsEveryLiveSession(t *testing.T) {
	var logCalls [][]string
	stubSessionContainerExec(t, []byte("aaaa11112222\nbbbb33334444\n"), &logCalls)

	logs, err := SessionContainerLogs("bubble-x-abc", "bubble-x-abc")
	require.NoError(t, err)

	require.Len(t, logCalls, 2,
		"concurrent sessions of one project share a label, and this phase is what legalized them; presenting one arbitrary container's output as the project's misinforms the reader")
	require.Equal(t, []string{"sudo", "nerdctl", "logs", "aaaa11112222"}, logCalls[0])
	require.Equal(t, []string{"sudo", "nerdctl", "logs", "bbbb33334444"}, logCalls[1])
	for _, call := range logCalls {
		id := call[len(call)-1]
		require.Len(t, strings.Fields(id), 1,
			"a whitespace-bearing ID argument makes nerdctl logs fail, and the only caller discards that error")
	}

	require.Contains(t, string(logs), "body of aaaa11112222")
	require.Contains(t, string(logs), "body of bbbb33334444")
	require.Contains(t, string(logs), "aaaa11112222")
	require.Contains(t, string(logs), "bbbb33334444")
	require.Equal(t, 2, strings.Count(string(logs), SessionLogDelimiterPrefix),
		"each block carries a delimiter naming its container, or a reader cannot tell which session produced which output")
}

func TestSessionContainerLogs_SingleIDStillCarriesItsDelimiter(t *testing.T) {
	var logCalls [][]string
	stubSessionContainerExec(t, []byte("cafe5678\n"), &logCalls)

	logs, err := SessionContainerLogs("bubble-x-abc", "bubble-x-abc")
	require.NoError(t, err)
	require.Len(t, logCalls, 1)
	require.Equal(t, []string{"sudo", "nerdctl", "logs", "cafe5678"}, logCalls[0])
	require.Contains(t, string(logs), SessionLogDelimiterPrefix+"cafe5678",
		"the format must not change shape between one session and two, or a reader has to guess whether a header is missing or the tail is truncated")
	require.Contains(t, string(logs), "body of cafe5678")
}

func TestSessionContainerLogs_ZeroIDsReturnsNil(t *testing.T) {
	for _, idOut := range []string{"", "   ", "\n \n\t\n"} {
		stubSessionContainerExec(t, []byte(idOut), nil)

		logs, err := SessionContainerLogs("bubble-x-abc", "bubble-x-abc")
		require.NoError(t, err)
		require.Nil(t, logs, "no live container means no logs and no error")
	}
}

func TestSessionContainerLogs_WrapsPerContainerFailure(t *testing.T) {
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })
	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "nerdctl ps"):
			return []byte("aaaa11112222\nbbbb33334444\n"), nil
		case strings.Contains(joined, "nerdctl logs") && args[len(args)-1] == "bbbb33334444":
			return []byte("no such container"), fakeExitError(1)
		case strings.Contains(joined, "nerdctl logs"):
			return []byte("ok\n"), nil
		}
		t.Fatalf("unexpected runShellExec args: %v", args)
		return nil, nil
	}

	logs, err := SessionContainerLogs("bubble-x-abc", "bubble-x-abc")
	require.Error(t, err,
		"a partial tail presented as the whole is worse than no tail; the failure must surface rather than be silently truncated")
	require.Contains(t, err.Error(), "Failed to read session container logs")
	require.Contains(t, err.Error(), "no such container")
	require.Nil(t, logs)
}

func TestSessionContainerIDs_SplitsOnAnyWhitespace(t *testing.T) {
	require.Equal(t, []string{"aaaa", "bbbb"}, sessionContainerIDs([]byte("aaaa\nbbbb\n")))
	require.Equal(t, []string{"cafe"}, sessionContainerIDs([]byte("  cafe \n")))
	require.Empty(t, sessionContainerIDs([]byte("\n \t\n")))
}

func TestImageMarkerIsCurrent_MissingMarkerIsNotCurrentNoError(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	cfg, err := config.New("bubble-x-abc")
	require.NoError(t, err)

	current, err := ImageMarkerIsCurrent("bubble-x-abc", cfg)
	require.NoError(t, err)
	require.False(t, current)
}
