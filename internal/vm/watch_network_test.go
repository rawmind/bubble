package vm

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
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

func TestWatchingCanBeTurnedOff(t *testing.T) {
	origExec, origRead, origSink := runShellExec, readFromVM, warnSink
	t.Cleanup(func() { runShellExec, readFromVM, warnSink = origExec, origRead, origSink })
	var warnings bytes.Buffer
	warnSink = &warnings
	calls := 0
	runShellExec = func(string, ...string) ([]byte, error) { calls++; return nil, nil }
	cfg := bareRunArgsTestConfig(t, "bubble-x", "wanderer")

	t.Setenv(networkLogSwitch, "off")
	require.Empty(t, realWatchSandbox("vm0", cfg, ""))
	require.Zero(t, calls)
	require.Empty(t, warnings.String())

	t.Setenv(networkLogSwitch, "of")
	require.NotEmpty(t, realWatchSandbox("vm0", cfg, ""), "a typing mistake must not turn the log off silently")
	require.Contains(t, warnings.String(), `unknown BUBBLE_NETWORK_LOG "of"`)
}

func TestOnlyBridgeNetworksAreWatched(t *testing.T) {
	origExec, origRead, origSink := runShellExec, readFromVM, warnSink
	t.Cleanup(func() { runShellExec, readFromVM, warnSink = origExec, origRead, origSink })
	var warnings bytes.Buffer
	warnSink = &warnings
	runShellExec = func(string, ...string) ([]byte, error) { return nil, nil }
	conflist := limitedConflist
	readFromVM = func(string, ...string) ([]byte, error) { return []byte(conflist), nil }
	cfg := bareRunArgsTestConfig(t, "bubble-x", "wanderer")

	require.NotEmpty(t, realWatchSandbox("vm0", cfg, "mynet"))
	require.Empty(t, warnings.String())
	conflist = strings.Replace(limitedConflist, `"type":"bridge"`, `"type":"ipvlan"`, 1)
	require.Empty(t, realWatchSandbox("vm0", cfg, "mynet"))
	require.Contains(t, warnings.String(), "mynet is not a bridge network")
}

func TestResetGoesOnWhenTheWatcherCannotBeRemoved(t *testing.T) {
	origRemove, origSink := removeWatch, warnSink
	t.Cleanup(func() { removeWatch, warnSink = origRemove, origSink })
	var warnings bytes.Buffer
	warnSink = &warnings
	removeWatch = func(string, config.Config) error { return errors.New("nft: not found") }
	stageFakeLimaSSHConfig(t, "bubble-testshell-0000000000000000")
	cfg := syncWorkspaceTestConfig(t)
	stubResetLiveSessions(t, nil)
	_, copies, _ := stubResetVMCalls(t)

	require.NoError(t, ResetWorkspace(cfg.Name, cfg, t.TempDir(), true))
	require.Equal(t, 1, *copies)
	require.Contains(t, warnings.String(), "nft: not found")
}
