package vm

import (
	"fmt"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
)

// hostShare is the fraction of host CPU/memory allocated to the sandbox VM
// (D-03/D-04), matching ai-sandbox/run-vm.sh's HOST_SHARE="0.9".
const hostShare = 0.9

// hostCPUs is an overridable package-level var (not a bare function call)
// so sandboxResources can be tested hermetically against a fixed core
// count, matching internal/preflight's lookPath/runVersion pattern.
var hostCPUs = runtime.NumCPU

// runSysctlMemsize is an overridable package-level var wrapping the one
// external subprocess call this package needs for memory sizing — there is
// no portable Go stdlib API for total system memory, so this macOS-only
// `sysctl -n hw.memsize` call (matching the project's macOS-only
// constraint) is the minimal necessary escape hatch.
var runSysctlMemsize = func() ([]byte, error) {
	return exec.Command("sysctl", "-n", "hw.memsize").Output()
}

// hostMemoryBytes returns the host's total physical memory in bytes,
// parsed from runSysctlMemsize's trimmed output. It never panics — a
// non-numeric or malformed output returns a wrapped, non-nil error.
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

// sandboxResources computes the sandbox VM's CPU count and memory size (in
// GiB), both floored at hostShare (90%) of host capacity (D-03/D-04),
// matching ai-sandbox/run-vm.sh's bc-based truncation (bc's default
// scale=0 truncates the final division; Go's int(...) conversion truncates
// toward zero, matching that behavior for positive values).
func sandboxResources() (cpus int, memGiB float64, err error) {
	cpus = int(float64(hostCPUs()) * hostShare)
	if cpus < 1 {
		cpus = 1
	}

	memBytes, err := hostMemoryBytes()
	if err != nil {
		return 0, 0, err
	}
	memGiB = float64(memBytes) * hostShare / (1024 * 1024 * 1024)

	return cpus, memGiB, nil
}
