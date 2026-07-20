package vm

import _ "embed"

//go:embed provision/setup.sh
var provisionScript string

//go:embed provision/probe.sh
var probeScript string

const guestSentinelPath = "/var/lib/bubble/.setup-complete"
