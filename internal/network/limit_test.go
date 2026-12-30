package network

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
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

func TestRemoveLimitRemovesTheProxyAndTheNetwork(t *testing.T) {
	cfg := config.Config{Name: "bubble-x"}
	exists := false
	var calls []string
	vm := &fakeVM{run: func(args ...string) ([]byte, error) {
		if slices.Contains(args, "inspect") {
			if exists {
				return nil, nil
			}
			return []byte("no such network"), errors.New("exit status 1")
		}
		calls = append(calls, strings.Join(args, " "))
		return nil, nil
	}}
	require.NoError(t, RemoveLimit(vm, cfg))
	require.Empty(t, calls)

	exists = true
	require.NoError(t, RemoveLimit(vm, cfg))
	require.Contains(t, calls[0], "bubble-remove-limit "+limitID("bubble-x_limited"))
	require.Contains(t, calls[1], "network rm bubble-x_limited")
}

func TestFirewallLetsTheSandboxReachOnlyItsProxy(t *testing.T) {
	_, chain, found := strings.Cut(limitScript, "chain from_agent {\n")
	require.True(t, found)
	chain, _, _ = strings.Cut(chain, "}\n")
	var rules []string
	for line := range strings.Lines(chain) {
		rules = append(rules, strings.TrimSpace(line))
	}
	require.Equal(t, []string{
		"type filter hook prerouting priority -300; policy accept;",
		`iifname != "$bridge" ip daddr $gateway tcp dport 8888 drop`,
		`iifname != "$bridge" accept`,
		"tcp flags & (fin | syn | rst | ack) == syn limit rate over 50/second burst 1000 packets drop",
		"ip daddr $gateway tcp dport 8888 accept",
		"drop",
	}, rules[:6])
}

func TestFirewallKeepsTheProxyOffPrivateNetworks(t *testing.T) {
	_, chain, found := strings.Cut(limitScript, "chain from_proxy {\n")
	require.True(t, found)
	private, rest, found := strings.Cut(chain, "    tcp dport { 80, 443 } accept\n")
	require.True(t, found)
	require.True(t, strings.HasPrefix(rest, "    drop\n"))
	for _, network := range []string{"10.0.0.0/8", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16", "::ffff:0:0/96", "fc00::/7", "fe80::/10"} {
		require.Regexp(t, `daddr \{[^}]*`+regexp.QuoteMeta(network)+`[^}]*\} drop`, private, network)
	}
}

func TestTheProxyCannotHideRequestsInAFlood(t *testing.T) {
	require.Contains(t, limitScript, "\nclient_persistent_connections off\n")
	require.Contains(t, limitScript, "-p LogRateLimitIntervalSec=0 ")
}

func TestProxyArgsRefusesAnyOtherNetwork(t *testing.T) {
	cfg := config.Config{Name: "bubble-x", LimitSites: true, SiteProxy: "http://10.4.7.1:8888"}
	for _, network := range []string{"", "bridge", "bubble-x_default", "bubble-y_limited"} {
		_, err := ProxyArgs(cfg, network)
		require.ErrorContains(t, err, "not enforced", network)
	}
	args, err := ProxyArgs(cfg, "bubble-x_limited")
	require.NoError(t, err)
	require.Contains(t, args, "HTTPS_PROXY=http://10.4.7.1:8888")
}
