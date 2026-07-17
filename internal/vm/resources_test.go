package vm

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestSandboxResources_NinetyPercentOfHost proves sandboxResources computes
// cpus/memGiB as 90% of a hermetically-overridden host CPU count and
// memory size (D-03/D-04), never invoking the real runtime.NumCPU/sysctl.
func TestSandboxResources_NinetyPercentOfHost(t *testing.T) {
	origCPUs, origMem := hostCPUs, runSysctlMemsize
	t.Cleanup(func() { hostCPUs, runSysctlMemsize = origCPUs, origMem })

	hostCPUs = func() int { return 10 }
	runSysctlMemsize = func() ([]byte, error) { return []byte("34359738368\n"), nil } // 32 GiB

	cpus, memGiB, err := sandboxResources()
	require.NoError(t, err)
	require.Equal(t, 9, cpus, "int(10*0.9) truncated toward zero must be 9")
	require.InDelta(t, 28.8, memGiB, 0.0001, "32 GiB * 0.9 must be 28.8 GiB")
}

// TestHostMemoryBytes_NonNumericOutputReturnsError proves hostMemoryBytes
// never panics on malformed sysctl output, returning a non-nil error
// instead.
func TestHostMemoryBytes_NonNumericOutputReturnsError(t *testing.T) {
	orig := runSysctlMemsize
	t.Cleanup(func() { runSysctlMemsize = orig })

	runSysctlMemsize = func() ([]byte, error) { return []byte("not a number\n"), nil }

	_, err := hostMemoryBytes()
	require.Error(t, err)
}
