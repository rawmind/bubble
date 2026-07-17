package vm

import _ "embed"

//go:embed provision/setup.sh
var provisionScript string

//go:embed provision/probe.sh
var probeScript string

// guestSentinelPath is the VM-side marker file bubble's provision script
// touches after gVisor/CNI/loopback-patch setup completes successfully
// (D-07/D-09). This literal MUST stay in sync with the hardcoded path
// inside provision/setup.sh and provision/probe.sh — Go constants cannot
// be interpolated into embedded shell scripts, so the three occurrences
// are maintained by convention, not by code sharing.
const guestSentinelPath = "/var/lib/bubble/.setup-complete"
