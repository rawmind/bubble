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

	"bubble/internal/naming"
)

func TestIntegration_LeftoverBuildIsStopped(t *testing.T) {
	requireRealVM(t)
	bin := buildBinary(t)
	proj := reusedProject(t)
	name, err := naming.NameWithPostfix(proj)
	require.NoError(t, err)
	_, stderr, code := runBubbleRun(t, bin, proj, "", "--", "true")
	require.Zero(t, code, stderr)

	guest := func(script string) string {
		out, _ := exec.Command("limactl", "shell", "--workdir", "/", name, "--", "sh", "-c", script).Output()
		return strings.TrimSpace(string(out))
	}
	const builds = `pgrep -x buildctl`
	const step = `pgrep -fx 'sleep 987'`

	slow := filepath.Join(t.TempDir(), "Dockerfile")
	require.NoError(t, os.WriteFile(slow, []byte("FROM alpine:latest\nRUN sleep 987\n"), 0o644))
	cmd := bubbleRunCmd(bin, proj, "", "-f", slow, "--", "true")
	require.NoError(t, cmd.Start())
	require.Eventually(t, func() bool { return guest(step) != "" }, 3*time.Minute, time.Second, "the slow build never started")
	require.NoError(t, cmd.Process.Kill())
	_ = cmd.Wait()
	time.Sleep(3 * time.Second)
	require.NotEmpty(t, guest(builds), "the build ended with bubble, so this proved nothing")

	_, stderr, code = runBubbleRun(t, bin, proj, "", "--", "true")
	require.Zero(t, code, stderr)
	require.Empty(t, guest(builds), "the leftover build is still running")
	require.Eventually(t, func() bool { return guest(step) == "" }, time.Minute, time.Second, "the build step goes on in the VM")

	_, stderr, code = runBubbleRun(t, bin, proj, "", "--", "true")
	require.Zero(t, code, stderr)
	require.NotContains(t, stderr, "rebuilding", "the finished build must count as current")
}
