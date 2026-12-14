package vm

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestBuildLimaConfig_RoundTripsExpectedFields(t *testing.T) {
	out, err := buildLimaConfig(9, 28.8, "sample-script-text", "/Users/testuser/project", false)
	require.NoError(t, err)

	var cfg limaConfig
	require.NoError(t, yaml.Unmarshal(out, &cfg))

	require.Equal(t, "20GiB", cfg.Disk, "default mode must keep the 20GiB per-project disk")

	require.Equal(t, []string{"template:_images/ubuntu"}, cfg.Base,
		"must never be template:default — it silently drags in an implicit read-only \"~\" mount via template:_default/mounts, exposing the whole host home directory to the VM (Lima issues #873, #2437)")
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
	}, cfg.Mounts)
}

func TestBuildLimaConfig_PerProjectMountsOnlyTheProjectReadOnly(t *testing.T) {
	out, err := buildLimaConfig(4, 8.0, "sample-script-text", "/tmp/some-project", false)
	require.NoError(t, err)

	var cfg limaConfig
	require.NoError(t, yaml.Unmarshal(out, &cfg))

	require.Equal(t, []limaMountEntry{{Location: "/tmp/some-project", Writable: false}}, cfg.Mounts,
		"bubble must request no writable host mount: the export output dir is written by host-side bubble only")
}

func TestBuildLimaConfigSharedHasNoMounts(t *testing.T) {
	out, err := buildLimaConfig(4, 8.0, "sample-script-text", "/Users/testuser/project", true)
	require.NoError(t, err)
	require.Contains(t, string(out), "mounts: []", "bubble itself must request no mount for the shared VM")

	var cfg limaConfig
	require.NoError(t, yaml.Unmarshal(out, &cfg))

	require.Empty(t, cfg.Mounts, "shared mode mounts no host directory")
	require.Equal(t, sharedDiskSize, cfg.Disk, "shared VM must use the larger shared disk")
}

func TestProvisionScript_TargetsCorrectedCNIPath(t *testing.T) {
	require.GreaterOrEqual(t, strings.Count(provisionScript, "nerdctl-bridge.conflist"), 1)
	require.Equal(t, 0, strings.Count(provisionScript, "net.d/default/nerdctl"))
}

func TestProvisionScript_LoopbackPluginIsAppended(t *testing.T) {
	require.Contains(t, provisionScript, `(.plugins | map(select(.type != "loopback"))) + [{"type":"loopback"}]`,
		"the loopback plugin must be APPENDED, never prepended: nerdctl reads the host bridge interface name "+
			"from plugins[0] only, so moving the bridge plugin off index 0 makes `nerdctl network rm` skip "+
			"bridge teardown and leak the br-<id> link into the next compose up")
	require.NotContains(t, provisionScript, `[{"type":"loopback"}] + .plugins`)
	require.Contains(t, provisionScript, `.plugins[-1].type == "loopback"`,
		"the idempotence guard must assert loopback is LAST, matching the append it guards")
}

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

func TestBuildLimaConfig_MemoryIsExactMiBMultiple(t *testing.T) {
	memGiBValues := []float64{32.4, 28.8, 15.9, 7.2, 0.05, 63.999}

	for _, memGiB := range memGiBValues {
		t.Run(fmt.Sprintf("%.3fGiB", memGiB), func(t *testing.T) {
			out, err := buildLimaConfig(4, memGiB, "sample-script-text", "/tmp/proj", false)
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
