package vm

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const limitedConflist = `{"name":"n","plugins":[{"type":"bridge","bridge":"br-abc","ipam":{"ranges":[[{"gateway":"10.4.7.1","subnet":"10.4.7.0/24"}]]}},{"type":"loopback"}]}`

func TestSessionNetworkLimitsTheSandbox(t *testing.T) {
	origExec, origAsk, origRead := runShellExec, askVM, readFromVM
	t.Cleanup(func() { runShellExec, askVM, readFromVM = origExec, origAsk, origRead })
	cfg := bareRunArgsTestConfig(t, "bubble-x", "wanderer")
	cfg.LimitSites = true
	cfg.AllowedSites = []string{"github.com"}

	composeNetwork := false
	askVM = func(_ string, args ...string) ([]byte, error) {
		if composeNetwork {
			return nil, nil
		}
		return []byte("no such network"), errors.New("exit status 1")
	}
	readFromVM = func(string, ...string) ([]byte, error) { return []byte(limitedConflist), nil }
	var limit, create []string
	runShellExec = func(_ string, args ...string) ([]byte, error) {
		if slices.Contains(args, "create") {
			create = args
		}
		if slices.Contains(args, "inspect") {
			return []byte("no such network"), errors.New("exit status 1")
		}
		if slices.Contains(args, "bubble-limit-network") {
			limit = args
		}
		return nil, nil
	}

	release, err := acquireWorkspaceLock(cfg.SandboxDir)
	require.NoError(t, err)
	origTimeout := workspaceLockTimeout
	workspaceLockTimeout = 0
	_, _, err = sessionNetwork("bubble-x", cfg, "")
	workspaceLockTimeout = origTimeout
	require.ErrorContains(t, err, "setting up the network for allow:", "two first starts at once must not set up the network together")
	require.Empty(t, create)
	release()

	network, limited, err := sessionNetwork("bubble-x", cfg, "")
	require.NoError(t, err)
	require.Equal(t, "bubble-x_limited", network)
	require.Equal(t, []string{"sudo", "nerdctl", "network", "create", "--internal", "bubble-x_limited"}, create)
	require.Equal(t, []string{"br-abc", "10.4.7.1", "24"}, limit[5:8])
	require.Equal(t, `^github\.com$`, limit[len(limit)-1])

	args, err := buildContainerCommandArgs("bubble-x", "/ws", limited, network, "c", []string{"true"})
	require.NoError(t, err)
	require.Contains(t, strings.Join(args, " "), "--network bubble-x_limited -e HTTP_PROXY=http://10.4.7.1:8888")

	_, _, err = sessionNetwork("bubble-x", cfg, "mynet")
	require.ErrorContains(t, err, "--network")
	composeNetwork = true
	_, _, err = sessionNetwork("bubble-x", cfg, "")
	require.ErrorContains(t, err, "bubble compose down")
}

func TestALimitedSandboxNeverStartsUnlimited(t *testing.T) {
	cfg := bareRunArgsTestConfig(t, "bubble-x", "wanderer")
	cfg.LimitSites = true
	for _, network := range []string{"", "bubble-x_default", "bubble-x_limited"} {
		_, err := buildContainerCommandArgs("bubble-x", "/ws", cfg, network, "c", []string{"true"})
		require.ErrorContains(t, err, "not enforced", network)
	}
	cfg.SiteProxy = "http://10.4.7.1:8888"
	_, err := buildContainerCommandArgs("bubble-x", "/ws", cfg, "", "c", []string{"true"})
	require.ErrorContains(t, err, "not enforced")
}
