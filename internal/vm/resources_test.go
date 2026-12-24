package vm

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSandboxResources_MostCPUsAndAThirdOfMemory(t *testing.T) {
	origCPUs, origMem := hostCPUs, runSysctlMemsize
	t.Cleanup(func() { hostCPUs, runSysctlMemsize = origCPUs, origMem })

	hostCPUs = func() int { return 10 }
	runSysctlMemsize = func() ([]byte, error) { return []byte("34359738368\n"), nil }

	cpus, memGiB, err := sandboxResources()
	require.NoError(t, err)
	require.Equal(t, 9, cpus, "int(10*0.9) truncated toward zero must be 9")
	require.InDelta(t, 9.6, memGiB, 0.0001, "32 GiB * 0.3 must be 9.6 GiB")
}

func TestHostMemoryBytes_NonNumericOutputReturnsError(t *testing.T) {
	orig := runSysctlMemsize
	t.Cleanup(func() { runSysctlMemsize = orig })

	runSysctlMemsize = func() ([]byte, error) { return []byte("not a number\n"), nil }

	_, err := hostMemoryBytes()
	require.Error(t, err)
}
