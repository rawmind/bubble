//go:build integration

package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/naming"
)

const composeManifest = `services:
  web:
    image: nginx:alpine
`

func TestIntegration_ComposeLifecycle(t *testing.T) {
	requireRealVM(t)

	bin := buildBinary(t)
	proj := scratchProject(t)
	require.NoError(t, os.WriteFile(filepath.Join(proj, "compose.yaml"), []byte(composeManifest), 0o644))

	name, err := naming.NameWithPostfix(proj)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)

	t.Cleanup(func() {
		out, err := runBubble(t, bin, proj, "compose", "down")
		t.Logf("teardown: bubble compose down (%v): %s", err, strings.TrimSpace(out))
		out, err = runBubble(t, bin, proj, "destroy")
		t.Logf("teardown: bubble destroy (%v): %s", err, strings.TrimSpace(out))
		_ = os.RemoveAll(cfg.SandboxDir)
	})

	up, err := runBubbleTimeout(t, bin, proj, shellTimeout, "compose", "up")
	require.NoError(t, err,
		"cold `bubble compose up` (no prior shell) must bring the stack up detached: %s", up)

	require.FileExists(t, cfg.ComposeLogPath(),
		"bubble compose up must capture its transcript to a host-visible compose.log")

	ps, err := runBubble(t, bin, proj, "compose", "ps")
	require.NoError(t, err, "bubble compose ps must succeed host-side: %s", ps)
	require.Contains(t, ps, "web", "bubble compose ps must list the `web` service: %s", ps)

	probe := `bash -c 'exec 3<>/dev/tcp/web/80' && printf '%s\n' BUBBLE""WEBOK || printf '%s\n' BUBBLE""WEBFAIL`
	shellOut := enterShell(t, bin, proj, probe)
	require.Contains(t, shellOut, "BUBBLEWEBOK",
		"a bubble shell must auto-join the compose network and reach `web:80` by name over TCP: %s", shellOut)
	require.NotContains(t, shellOut, "BUBBLEWEBFAIL", shellOut)

	logsOut, err := runBubble(t, bin, proj, "compose", "logs", "web")
	require.NoError(t, err,
		"bubble compose logs web must stream host-side and return (non-follow): %s", logsOut)

	restartOut, err := runBubble(t, bin, proj, "compose", "restart", "web")
	require.NoError(t, err,
		"bubble compose restart web must restart the service without a down/up cycle: %s", restartOut)

	down, err := runBubble(t, bin, proj, "compose", "down")
	require.NoError(t, err,
		"bubble compose down must tear the stack + network down: %s", down)

	psAfter, _ := runBubble(t, bin, proj, "compose", "ps")
	require.NotContains(t, psAfter, "Up",
		"after bubble compose down, no service may still be running: %s", psAfter)

	reup, reupErr := runBubbleTimeout(t, bin, proj, shellTimeout, "compose", "up")
	if reupErr != nil {
		require.Contains(t, reup, "bubble destroy",
			"a down→up cycle that hits a stale bridge must surface the `bubble destroy` diagnostic, never an opaque nerdctl error: %s", reup)
	}
}

func TestIntegration_ComposeMissingFileFailsHostSide(t *testing.T) {
	requireRealVM(t)

	bin := buildBinary(t)
	proj := scratchProject(t)

	out, err := runBubble(t, bin, proj, "compose", "up")
	require.Error(t, err,
		"bubble compose up with no compose file must fail: %s", out)
	require.NotContains(t, strings.ToLower(out), "limactl",
		"a missing compose file must fail host-side before any VM work — no limactl invocation: %s", out)
}
