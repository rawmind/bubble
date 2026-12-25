//go:build integration

package integration

import (
	"bytes"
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

func TestIntegration_DestroyLeftoverVMKeepsSharedSandbox(t *testing.T) {
	requireRealVM(t)
	bin := buildBinary(t)
	proj := scratchProject(t)
	name, err := naming.NameWithPostfix(proj)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)
	t.Cleanup(func() {
		for _, vm := range []string{name, "bubble-shared"} {
			out, derr := exec.Command("limactl", "delete", "-f", vm).CombinedOutput()
			t.Logf("teardown: limactl delete %s (%v): %s", vm, derr, strings.TrimSpace(string(out)))
		}
		_ = os.RemoveAll(cfg.OutputDir())
		_ = os.RemoveAll(cfg.SandboxDir)
	})

	_, stderr, code := runBubbleRun(t, bin, proj, "", "--", "true")
	require.Equal(t, 0, code, stderr)
	_, stderr, code = runBubbleRun(t, bin, proj, "", "--shared", "--", "true")
	require.Equal(t, 0, code, stderr)
	binding, hasBinding, err := config.ReadBinding(cfg)
	require.NoError(t, err)
	require.True(t, hasBinding)
	require.Equal(t, config.BindingModeShared, binding.Mode)
	require.NoError(t, os.MkdirAll(cfg.OutputDir(), 0o755))
	require.NoError(t, os.WriteFile(cfg.PatchFilePath(), []byte("kept\n"), 0o644))

	session := bubbleRunCmd(bin, proj, "", "--shared", "--", "sleep", "300")
	var sessionErr bytes.Buffer
	session.Stderr = &sessionErr
	session.WaitDelay = time.Second
	require.NoError(t, session.Start())
	t.Cleanup(func() { _ = session.Process.Kill(); _ = session.Wait() })
	require.Eventually(t, func() bool { return len(liveRunContainers(t, "bubble-shared", name)) == 1 }, 3*time.Minute, time.Second, sessionErr.String())

	destroyOut, err := runBubble(t, bin, proj, "destroy")
	require.NoError(t, err, destroyOut)
	listed, err := exec.Command("limactl", "list", "--format", "{{.Name}}").Output()
	require.NoError(t, err)
	require.NotContains(t, strings.Fields(string(listed)), name, "the old per-project VM must be gone")

	require.FileExists(t, cfg.BindingFilePath())
	require.FileExists(t, cfg.PatchFilePath())
	require.FileExists(t, filepath.Join(cfg.SandboxDir, "session.lock"))
	out, err := runBubble(t, bin, proj, "reset", "--force")
	require.Error(t, err, "a reset must still be refused while the shared session runs: %s", out)
	require.Contains(t, out, "refusing to reset")
	require.Len(t, liveRunContainers(t, "bubble-shared", name), 1, "the shared session must still run")
	require.Contains(t, destroyOut, "old per-project VM")
}
