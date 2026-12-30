package vm

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWatchedSandboxGetsTheAddressThatIsWatched(t *testing.T) {
	origExec, origAsk, origWatch, origSink := runShellExec, askVM, watchSandbox, warnSink
	t.Cleanup(func() { runShellExec, askVM, watchSandbox, warnSink = origExec, origAsk, origWatch, origSink })
	watchSandbox = realWatchSandbox
	var warnings bytes.Buffer
	warnSink = &warnings
	askVM = func(string, ...string) ([]byte, error) { return []byte("no such network"), fakeExitError(1) }
	var watch []string
	fail := false
	runShellExec = func(_ string, args ...string) ([]byte, error) {
		if slices.Contains(args, "bubble-watch-network") {
			watch = args
			if fail {
				return []byte("permission denied"), fakeExitError(1)
			}
		}
		return nil, nil
	}
	cfg := bareRunArgsTestConfig(t, "bubble-x", "wanderer")

	name, watched, err := sessionNetwork("vm0", cfg, "")
	require.NoError(t, err)
	require.Empty(t, name)
	require.Regexp(t, `^02(:[0-9a-f]{2}){5}$`, watched.SandboxMAC)
	require.Contains(t, watch, watched.SandboxMAC)
	args, err := buildContainerCommandArgs("vm0", "/ws", watched, name, "c", []string{"true"})
	require.NoError(t, err)
	require.Contains(t, strings.Join(args, " "), "--mac-address "+watched.SandboxMAC)
	require.Empty(t, warnings.String())

	_, again, err := sessionNetwork("vm0", cfg, "")
	require.NoError(t, err)
	require.NotEqual(t, watched.SandboxMAC, again.SandboxMAC, "two sandboxes in one network need their own addresses")

	fail = true
	_, unwatched, err := sessionNetwork("vm0", cfg, "")
	require.NoError(t, err, "a log that cannot start must not stop the session")
	require.Empty(t, unwatched.SandboxMAC)
	require.Contains(t, warnings.String(), "are not logged")
}

func TestResetRemovesTheWatcher(t *testing.T) {
	origExec := runShellExec
	t.Cleanup(func() { runShellExec = origExec })
	var got []string
	runShellExec = func(_ string, args ...string) ([]byte, error) { got = args; return nil, nil }
	require.NoError(t, realRemoveWatch("vm0", bareRunArgsTestConfig(t, "bubble-x", "wanderer")))
	require.Contains(t, got, "bubble-remove-watch")
}
