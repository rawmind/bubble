//go:build integration

package integration

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/naming"
)

func TestIntegration_DamagedUserIDRepairsItself(t *testing.T) {
	requireRealVM(t)
	bin := buildBinary(t)
	proj := scratchProject(t)
	name, err := naming.NameWithPostfix(proj)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)
	t.Cleanup(func() {
		out, derr := runBubble(t, bin, proj, "destroy")
		t.Logf("teardown: bubble destroy (%v): %s", derr, strings.TrimSpace(out))
		_ = os.RemoveAll(cfg.OutputDir())
		_ = os.RemoveAll(cfg.SandboxDir)
	})
	_, stderr, code := runBubbleRun(t, bin, proj, "", "--", "sh", "-c", "echo keep > agent.txt")
	require.Equal(t, 0, code, stderr)
	good, err := os.ReadFile(cfg.RunUserIDsCachePath())
	require.NoError(t, err)
	require.Regexp(t, `^[0-9]+:[0-9]+\n$`, string(good))

	damaged := strings.TrimSpace(string(good)) + "\ntime=\"x\" level=error msg=\"forward signal child exited\"\n"
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte(damaged), 0o644))
	stdout, stderr, code := runBubbleRun(t, bin, proj, "", "--", "cat", "agent.txt")
	require.Equal(t, 0, code, stderr)
	require.Contains(t, stdout, "keep")
	repaired, err := os.ReadFile(cfg.RunUserIDsCachePath())
	require.NoError(t, err)
	require.Equal(t, string(good), string(repaired))
}
