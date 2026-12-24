package vm

import (
	"fmt"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
)

const (
	hostCPUShare    = 0.9
	hostMemoryShare = 0.3
)

var hostCPUs = runtime.NumCPU

var runSysctlMemsize = func() ([]byte, error) {
	return exec.Command("sysctl", "-n", "hw.memsize").Output()
}

func hostMemoryBytes() (uint64, error) {
	out, err := runSysctlMemsize()
	if err != nil {
		return 0, fmt.Errorf("bubble: error: could not determine host memory size: %w", err)
	}

	memBytes, err := strconv.ParseUint(strings.TrimSpace(string(out)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("bubble: error: could not parse host memory size %q: %w", strings.TrimSpace(string(out)), err)
	}

	return memBytes, nil
}

func sandboxResources() (cpus int, memGiB float64, err error) {
	cpus = int(float64(hostCPUs()) * hostCPUShare)
	if cpus < 1 {
		cpus = 1
	}

	memBytes, err := hostMemoryBytes()
	if err != nil {
		return 0, 0, err
	}
	memGiB = float64(memBytes) * hostMemoryShare / (1024 * 1024 * 1024)

	return cpus, memGiB, nil
}
