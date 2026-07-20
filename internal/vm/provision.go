package vm

import _ "embed"

var provisionScript string

var probeScript string

const guestSentinelPath = "/var/lib/bubble/.setup-complete"
