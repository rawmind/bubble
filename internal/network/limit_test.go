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
