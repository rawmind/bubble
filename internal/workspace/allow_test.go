package workspace

import (
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func readAllowFrom(t *testing.T, doc string) (Workspace, error) {
	t.Helper()
	var w Workspace
	require.NoError(t, yaml.Unmarshal([]byte(doc), &w))
	return w, w.readAllow()
}

func TestAllowListsSites(t *testing.T) {
	w, err := readAllowFrom(t, `allow: [GitHub.com, "*.npmjs.org", github.com]`)
	require.NoError(t, err)
	require.True(t, w.LimitSites)
	require.Equal(t, []string{"github.com", "*.npmjs.org"}, w.Allow)
}

func TestOnlyAMissingAllowLeavesTheSandboxOpen(t *testing.T) {
	w, err := readAllowFrom(t, "main: /x")
	require.NoError(t, err)
	require.False(t, w.LimitSites)

	w, err = readAllowFrom(t, "allow: []")
	require.NoError(t, err)
	require.True(t, w.LimitSites)
	require.Empty(t, w.Allow)

	for _, doc := range []string{"allow:", "allow: ~", "allow: github.com", "allow: {github.com: true}"} {
		_, err := readAllowFrom(t, doc)
		require.ErrorContains(t, err, "give a list", doc)
	}
}

func TestAllowRefusesWhatIsNotASiteName(t *testing.T) {
	for _, site := range []string{"https://github.com", "github.com:443", "github.com/rawmind", "localhost", "192.168.5.2", "*", "*.", "*.com", "*.com.", "a.*.com", "github.com.", "-a.com", "", "a b.com", "a.com\nb.com", "gïthub.com"} {
		var w Workspace
		w.AllowNode = yaml.Node{Kind: yaml.SequenceNode, Content: []*yaml.Node{{Kind: yaml.ScalarNode, Tag: "!!str", Value: site}}}
		require.ErrorContains(t, w.readAllow(), "is not a site name", site)
	}
}
