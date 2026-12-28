package vm

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const limitedConflist = `{"name":"n","plugins":[{"type":"bridge","bridge":"br-abc","ipam":{"ranges":[[{"gateway":"10.4.7.1","subnet":"10.4.7.0/24"}]]}},{"type":"loopback"}]}`

func TestSiteFiltersMatchOnlyTheListedSites(t *testing.T) {
	filters := siteFilters([]string{"github.com", "*.npmjs.org"})
	allowed := func(host string) bool {
		return slices.ContainsFunc(filters, func(f string) bool { return regexp.MustCompile(f).MatchString(host) })
	}
	for _, host := range []string{"github.com", "registry.npmjs.org", "a.b.npmjs.org"} {
		require.True(t, allowed(host), host)
	}
	for _, host := range []string{"gist.github.com", "github.com.evil.com", "evilgithub.com", "githubxcom", "npmjs.org", "evilnpmjs.org", "registry.npmjs.org.evil.com", ""} {
		require.False(t, allowed(host), host)
	}
}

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
		if slices.Contains(args, limitNetworkScript) {
			limit = args
		}
		return nil, nil
	}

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

func TestParseBridgeAddressRefusesWhatTheFirewallCannotCover(t *testing.T) {
	addr, err := parseBridgeAddress([]byte(limitedConflist))
	require.NoError(t, err)
	require.Equal(t, "br-abc", addr.bridge)
	require.Equal(t, "10.4.7.1", addr.gateway.String())
	require.Equal(t, 24, addr.prefix)

	for name, conflist := range map[string]string{
		"not json":   "{",
		"no bridge":  `{"plugins":[{"type":"loopback"}]}`,
		"no name":    strings.Replace(limitedConflist, "br-abc", "", 1),
		"IPv6":       strings.NewReplacer("10.4.7.1", "fd00::1", "10.4.7.0/24", "fd00::/64").Replace(limitedConflist),
		"two ranges": strings.Replace(limitedConflist, `]]}}`, `],[{"gateway":"fd00::1","subnet":"fd00::/64"}]]}}`, 1),
	} {
		_, err := parseBridgeAddress([]byte(conflist))
		require.Error(t, err, name)
	}
}

func TestResetRemovesTheProxyAndTheNetwork(t *testing.T) {
	origExec, origAsk := runShellExec, askVM
	t.Cleanup(func() { runShellExec, askVM = origExec, origAsk })
	cfg := bareRunArgsTestConfig(t, "bubble-x", "wanderer")
	exists := false
	askVM = func(string, ...string) ([]byte, error) {
		if exists {
			return nil, nil
		}
		return []byte("no such network"), errors.New("exit status 1")
	}
	var calls []string
	runShellExec = func(_ string, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		return nil, nil
	}
	require.NoError(t, removeNetworkLimit("bubble-x", cfg))
	require.Empty(t, calls)

	exists = true
	require.NoError(t, removeNetworkLimit("bubble-x", cfg))
	require.Contains(t, calls[0], "bubble-remove-limit "+limitID("bubble-x_limited"))
	require.Contains(t, calls[1], "network rm bubble-x_limited")
}
