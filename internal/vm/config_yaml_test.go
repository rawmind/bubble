package vm

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// TestBuildLimaConfig_RoundTripsExpectedFields proves buildLimaConfig
// produces YAML that unmarshals back into the expected fields, sourcing
// the probe script from the embedded probeScript var (not the function's
// parameters).
func TestBuildLimaConfig_RoundTripsExpectedFields(t *testing.T) {
	out, err := buildLimaConfig(9, 28.8, "sample-script-text")
	require.NoError(t, err)

	var cfg limaConfig
	require.NoError(t, yaml.Unmarshal(out, &cfg))

	require.Equal(t, []string{"template:default"}, cfg.Base)
	require.Equal(t, 9, cfg.CPUs)
	require.Equal(t, "28.8GiB", cfg.Memory)
	require.True(t, cfg.Containerd.System)
	require.False(t, cfg.Containerd.User)

	require.Len(t, cfg.Provision, 1)
	require.Equal(t, "system", cfg.Provision[0].Mode)
	require.Equal(t, "sample-script-text", cfg.Provision[0].Script)

	require.Len(t, cfg.Probes, 1)
	require.Equal(t, "readiness", cfg.Probes[0].Mode)
	require.Contains(t, cfg.Probes[0].Script, "/var/lib/bubble/.setup-complete",
		"probe script must be sourced from the embedded probeScript var, not this test's provisionScript arg")
}

// TestProvisionScript_TargetsCorrectedCNIPath proves the embedded
// provision script targets the corrected default-bridge CNI conflist path,
// never the compose-network path the ai-sandbox prototype used.
func TestProvisionScript_TargetsCorrectedCNIPath(t *testing.T) {
	require.GreaterOrEqual(t, strings.Count(provisionScript, "nerdctl-bridge.conflist"), 1)
	require.Equal(t, 0, strings.Count(provisionScript, "net.d/default/nerdctl"))
}

// TestProvisionScript_LoopbackPluginIsPrepended proves the jq expression
// prepends the loopback plugin, never appends it — matching RESEARCH.md's
// verified-correct expression.
func TestProvisionScript_LoopbackPluginIsPrepended(t *testing.T) {
	require.Contains(t, provisionScript, `[{"type":"loopback"}] + .plugins`)
}
