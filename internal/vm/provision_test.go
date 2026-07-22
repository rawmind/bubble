package vm

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestProbeScript_TimeoutAccommodatesSlowGvisorDownload(t *testing.T) {
	const msg = "readiness probe must wait long enough for the ~160MB gVisor runsc package to download on a slow VM network; a 300s timeout aborts legitimate first-run provisioning and makes `bubble shell` appear to hang"
	require.Contains(t, probeScript, "TIMEOUT=1800s", msg)
	require.Contains(t, probeScript, `timeout "$TIMEOUT"`, msg)
}

func TestStartTimeouts_NotShorterThanReadinessProbe(t *testing.T) {
	const probeTimeout = 1800 * time.Second

	create, err := time.ParseDuration(createStartTimeout)
	require.NoError(t, err)
	resume, err := time.ParseDuration(resumeStartTimeout)
	require.NoError(t, err)

	require.GreaterOrEqual(t, create, probeTimeout,
		"createStartTimeout must be >= the readiness-probe timeout, otherwise limactl start aborts before first-run provisioning (gVisor download) can finish")
	require.GreaterOrEqual(t, resume, probeTimeout,
		"resumeStartTimeout must be >= the readiness-probe timeout; a resumed VM re-runs system provisioning and re-downloads gVisor if runsc is missing")
}
