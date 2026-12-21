//go:build integration

package integration

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/naming"
)

const stuckCheckSSH = `#!/bin/sh
for arg in "$@"; do
  case "$arg" in
  *"/bin/bash')"*) echo hit >> "$STUCK_SSH_LOG"; exec sleep 400 ;;
  esac
done
exec /usr/bin/ssh "$@"
`

func TestIntegration_StuckStart(t *testing.T) {
	requireRealVM(t)
	bin := buildBinary(t)
	proj := scratchProject(t)
	name, err := naming.NameWithPostfix(proj)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = exec.Command("limactl", "stop", "--force", name).Run()
		out, derr := runBubble(t, bin, proj, "destroy")
		t.Logf("teardown: bubble destroy (%v): %s", derr, strings.TrimSpace(out))
		_ = os.RemoveAll(cfg.OutputDir())
		_ = os.RemoveAll(cfg.SandboxDir)
	})
	fake := t.TempDir()
	hits := filepath.Join(fake, "hits")
	require.NoError(t, os.WriteFile(filepath.Join(fake, "ssh"), []byte(stuckCheckSSH), 0o755))
	t.Setenv("STUCK_SSH_LOG", hits)
	t.Setenv("PATH", fake+string(os.PathListSeparator)+os.Getenv("PATH"))

	stuckRun := func(t *testing.T, limit time.Duration, args ...string) string {
		t.Helper()
		_ = os.Remove(hits)
		out, err, _ := bubbleWithin(t, limit, bin, proj, args...)
		require.NoError(t, err)
		require.FileExists(t, hits, "Lima's check was never held up, so this proved nothing")
		require.Contains(t, out, "the VM is ready, so bubble goes on")
		return out
	}

	t.Run("a new VM", func(t *testing.T) {
		stuckRun(t, 6*time.Minute, "run", "--", "sh", "-c", "echo keep > agent.txt; sync")
	})
	t.Run("a stopped VM", func(t *testing.T) {
		require.NoError(t, exec.Command("limactl", "stop", "--force", name).Run())
		require.Contains(t, stuckRun(t, 3*time.Minute, "run", "--", "cat", "agent.txt"), "keep")
	})
	t.Run("the VM can be used and stopped normally afterwards", func(t *testing.T) {
		out, err, _ := bubbleWithin(t, time.Minute, bin, proj, "run", "--", "cat", "agent.txt")
		require.NoError(t, err)
		require.Contains(t, out, "keep")
		require.NoError(t, exec.Command("limactl", "stop", name).Run())
	})
}
