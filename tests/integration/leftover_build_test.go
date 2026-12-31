//go:build integration

package integration

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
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

	guest := func(script string) (string, error) {
		out, err := exec.Command("limactl", "shell", "--workdir", "/", name, "--", "sh", "-c", script).Output()
		return strings.TrimSpace(string(out)), err
	}
	const builds = `-x buildctl`
	const step = `-fx 'sleep (987|25)'`
	running := func(pattern string) (bool, error) {
		out, err := guest("if pgrep " + pattern + " >/dev/null; then echo yes; elif [ $? -eq 1 ]; then echo no; else exit 1; fi")
		if err != nil || (out != "yes" && out != "no") {
			return false, fmt.Errorf("could not look for %s in the VM: %v: %s", pattern, err, out)
		}
		return out == "yes", nil
	}
	requireRunning := func(pattern string, want bool, message string) {
		t.Helper()
		got, err := running(pattern)
		require.NoError(t, err)
		require.Equal(t, want, got, message)
	}
	eventually := func(pattern string, want bool, limit time.Duration, message string) {
		t.Helper()
		require.Eventually(t, func() bool {
			got, err := running(pattern)
			return err == nil && got == want
		}, limit, time.Second, message)
	}
	t.Cleanup(func() {
		out, err := guest("sudo pkill -KILL -x buildctl; [ $? -le 1 ]")
		assert.NoError(t, err, "a build may be left in the VM that later tests use: %s", out)
	})
	interruptBuild := func(dockerfile string) {
		t.Helper()
		cmd := bubbleRunCmd(bin, proj, "", "-f", dockerfile, "--", "true")
		require.NoError(t, cmd.Start())
		defer func() {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}()
		eventually(step, true, 5*time.Minute, "the slow build never started")
		require.NoError(t, cmd.Process.Kill())
		_ = cmd.Wait()
		time.Sleep(3 * time.Second)
		requireRunning(builds, true, "the build ended with bubble, so this proved nothing")
	}

	dir := t.TempDir()
	endless := filepath.Join(dir, "endless.Dockerfile")
	require.NoError(t, os.WriteFile(endless, []byte("FROM alpine:latest\nRUN sleep 987\n"), 0o644))
	interruptBuild(endless)
	_, stderr, code = runBubbleRun(t, bin, proj, "", "--", "true")
	require.Zero(t, code, stderr)
	requireRunning(builds, false, "the leftover build is still running")
	eventually(step, false, time.Minute, "the build step goes on in the VM")

	_, stderr, code = runBubbleRun(t, bin, proj, "", "--", "true")
	require.Zero(t, code, stderr)
	require.NotContains(t, stderr, "rebuilding", "the finished build must count as current")

	slow := filepath.Join(dir, "slow.Dockerfile")
	require.NoError(t, os.WriteFile(slow, []byte(customDockerfileEndingOnRoot+"RUN sleep 25\n"), 0o644))
	interruptBuild(slow)
	_, stderr, code = runBubbleRun(t, bin, proj, "", "-f", slow, "--", "true")
	require.Zero(t, code, "the same build must work after it was interrupted: %s", stderr)
	requireRunning(builds, false, "a build is still running")
	_, stderr, code = runBubbleRun(t, bin, proj, "", "-f", slow, "--", "true")
	require.Zero(t, code, stderr)
	require.NotContains(t, stderr, "rebuilding", "the finished build must count as current")
}
