package vm

import (
	"fmt"
	"strconv"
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
	out, err := buildLimaConfig(9, 28.8, "sample-script-text", "/Users/testuser/project", "/Users/testuser/project/output")
	require.NoError(t, err)

	var cfg limaConfig
	require.NoError(t, yaml.Unmarshal(out, &cfg))

	require.Equal(t, []string{"template:_images/ubuntu"}, cfg.Base,
		"must never be template:default — it silently drags in an implicit read-only \"~\" mount via template:_default/mounts, which breaks the writable output mount nested under it (Lima issues #873, #2437)")
	require.Equal(t, 9, cfg.CPUs)
	require.Equal(t, "29491MiB", cfg.Memory)
	require.True(t, cfg.Containerd.System)
	require.False(t, cfg.Containerd.User)

	require.Len(t, cfg.Provision, 1)
	require.Equal(t, "system", cfg.Provision[0].Mode)
	require.Equal(t, "sample-script-text", cfg.Provision[0].Script)

	require.Len(t, cfg.Probes, 1)
	require.Equal(t, "readiness", cfg.Probes[0].Mode)
	require.Contains(t, cfg.Probes[0].Script, "/var/lib/bubble/.setup-complete",
		"probe script must be sourced from the embedded probeScript var, not this test's provisionScript arg")

	require.Equal(t, []limaMountEntry{
		{Location: "/Users/testuser/project", Writable: false},
		{Location: "/Users/testuser/project/output", Writable: true},
	}, cfg.Mounts)
}

// TestBuildLimaConfig_OnlyOutputMountIsWritable proves buildLimaConfig
// produces exactly two mounts in a fixed order: the project mount stays
// read-only (D-06's original invariant), and the new output-directory
// mount is the codebase's one deliberate, narrow exception to that
// invariant (D-02) — not a silent regression back to "everything
// writable".
func TestBuildLimaConfig_OnlyOutputMountIsWritable(t *testing.T) {
	absProjectPath := "/tmp/some-project"
	outputDir := "/tmp/some-output"
	out, err := buildLimaConfig(4, 8.0, "sample-script-text", absProjectPath, outputDir)
	require.NoError(t, err)

	var cfg limaConfig
	require.NoError(t, yaml.Unmarshal(out, &cfg))

	require.Len(t, cfg.Mounts, 2)
	require.Equal(t, absProjectPath, cfg.Mounts[0].Location)
	require.False(t, cfg.Mounts[0].Writable, "the project mount must remain read-only (D-06)")
	require.Equal(t, outputDir, cfg.Mounts[1].Location)
	require.True(t, cfg.Mounts[1].Writable, "the output mount must be writable — the one deliberate exception to D-06 (D-02)")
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

// TestProvisionScript_CreatesVMNativeClaudeJSONFile proves the embedded
// provision script (sourced via go:embed from setup.sh) genuinely contains
// the new idempotency-guarded /root/.claude.json file-creation block
// (G-03-21) — not merely present on disk.
func TestProvisionScript_CreatesVMNativeClaudeJSONFile(t *testing.T) {
	require.Contains(t, provisionScript, "/root/.claude.json")
	require.Contains(t, provisionScript, "if [ ! -f /root/.claude.json ]; then")
}

// parseLimaMemoryBytes parses a Lima Memory string (e.g. "29491MiB") into a
// byte count, using the same GiB/MiB/KiB unit conversion Lima itself
// performs. Suffixes are checked longest-first ("GiB"/"MiB"/"KiB" before the
// bare "B") so the trailing "B" in a multi-character unit is never matched
// prematurely.
func parseLimaMemoryBytes(t *testing.T, mem string) int64 {
	t.Helper()

	units := []struct {
		suffix     string
		multiplier float64
	}{
		{"GiB", 1024 * 1024 * 1024},
		{"MiB", 1024 * 1024},
		{"KiB", 1024},
		{"B", 1},
	}

	for _, u := range units {
		if strings.HasSuffix(mem, u.suffix) {
			numStr := strings.TrimSuffix(mem, u.suffix)
			val, err := strconv.ParseFloat(numStr, 64)
			require.NoError(t, err, "failed to parse numeric prefix of Memory string %q", mem)
			return int64(val * u.multiplier)
		}
	}

	t.Fatalf("unrecognized Memory string unit suffix: %q", mem)
	return 0
}

// TestBuildLimaConfig_MemoryIsExactMiBMultiple proves buildLimaConfig's
// Memory field, parsed back to bytes, is always an exact multiple of
// 1048576 (1 MiB) — for any memGiB value sandboxResources() can produce,
// not just the one host value the old test happened to check. This closes
// the gap TestBuildLimaConfig_RoundTripsExpectedFields missed: that test
// only round-trips the struct field as an opaque string, it never converts
// Memory to a byte count. A non-exact-multiple Memory value is rejected
// outright by Apple's Virtualization.framework with VZErrorDomain Code=2
// (02-UAT.md gaps G-02-1/G-02-2) — 32.4 is the exact host value from the
// live reproduction that previously produced byte count 34789235097
// (remainder 629145).
func TestBuildLimaConfig_MemoryIsExactMiBMultiple(t *testing.T) {
	memGiBValues := []float64{32.4, 28.8, 15.9, 7.2, 0.05, 63.999}

	for _, memGiB := range memGiBValues {
		t.Run(fmt.Sprintf("%.3fGiB", memGiB), func(t *testing.T) {
			out, err := buildLimaConfig(4, memGiB, "sample-script-text", "/tmp/proj", "/tmp/output")
			require.NoError(t, err)

			var cfg limaConfig
			require.NoError(t, yaml.Unmarshal(out, &cfg))

			memBytes := parseLimaMemoryBytes(t, cfg.Memory)
			require.Zero(t, memBytes%1048576,
				"Memory %q parsed to %d bytes, remainder %d mod 1048576 — Apple's Virtualization.framework rejects non-exact-MiB values with VZErrorDomain Code=2",
				cfg.Memory, memBytes, memBytes%1048576)
		})
	}
}
