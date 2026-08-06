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

func TestProvisionScript_AppendsLoopbackSoBridgeKeepsPluginsZero(t *testing.T) {
	const msg = "the default bridge conflist must end up as [<driver>..., loopback], never [loopback, ...]: " +
		"nerdctl reads the bridge interface name from plugins[0] only (pkg/netutil/netutil_unix.go clean() " +
		"and subnets()), so a leading loopback makes `nerdctl network rm` skip host bridge teardown and leak " +
		"the br-<id> link, which then collides with the next network's freshly allocated subnet"

	require.Contains(t, provisionScript, `.plugins[-1].type == "loopback"`, msg)
	require.Contains(t, provisionScript, `(.plugins | map(select(.type != "loopback"))) + [{"type":"loopback"}]`, msg)
	require.NotContains(t, provisionScript, `[{"type":"loopback"}] + .plugins`, msg)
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
