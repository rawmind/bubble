package vm

import (
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/network"
)

var realReadFromVM = readFromVM

func init() {
	readFromVM = func(name string, args ...string) ([]byte, error) { return runShellExec(name, args...) }
}

func stageNoisyVM(t *testing.T, script string) {
	t.Helper()
	stubbedProbe, stubbedRead := probeVM, readFromVM
	t.Cleanup(func() { probeVM, readFromVM = stubbedProbe, stubbedRead })
	probeVM, readFromVM = realProbeVM, realReadFromVM
	stageFakeLimactl(t, strayLogLine+"\n"+script+"\n"+strayLogLine)
}

func TestReadFromVM_KeepsTheMessagesOfAFailedCommand(t *testing.T) {
	stageNoisyVM(t, "echo part\necho 'no such file' >&2\nexit 3")
	out, err := readFromVM("vm0", "cat", "x")
	require.Error(t, err)
	require.Contains(t, string(out), "part")
	require.Contains(t, string(out), "no such file")
}

func TestLogLinesAreNotPartOfAnAnswer(t *testing.T) {
	t.Run("setup check", func(t *testing.T) {
		stageNoisyVM(t, "echo present")
		ready, err := checkSentinel("vm0")
		require.NoError(t, err)
		require.True(t, ready)
	})
	t.Run("no live sessions", func(t *testing.T) {
		stageNoisyVM(t, "true")
		sessions, err := ListLiveSessions(SharedVMName)
		require.NoError(t, err)
		require.Empty(t, sessions)
	})
	t.Run("live sessions", func(t *testing.T) {
		stageNoisyVM(t, "echo bubble-a")
		sessions, err := ListLiveSessions(SharedVMName)
		require.NoError(t, err)
		require.Equal(t, []string{"bubble-a"}, sessions)
	})
	t.Run("session logs", func(t *testing.T) {
		stageNoisyVM(t, `case "$*" in *" ps "*) echo abc123 ;; *" logs abc123") echo hello ;; *) exit 1 ;; esac`)
		logs, err := SessionContainerLogs("vm0", "bubble-a")
		require.NoError(t, err)
		require.Contains(t, string(logs), "hello")
	})
	t.Run("network config", func(t *testing.T) {
		stageNoisyVM(t, `case "$*" in *" cat "*) echo '{"plugins":[{"type":"loopback"},{"type":"bridge"}]}' ;; esac`)
		require.NoError(t, network.EnsureLoopback(Guest("vm0"), "bubble-a_default"))
	})
}
