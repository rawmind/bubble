//go:build integration

package integration

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/naming"
)

func bubbleWithin(t *testing.T, limit time.Duration, bin, proj string, args ...string) (string, error, time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = proj
	cmd.WaitDelay = time.Second
	started := time.Now()
	out, err := cmd.CombinedOutput()
	took := time.Since(started).Round(100 * time.Millisecond)
	t.Logf("bubble %v took %s (%v): %s", args, took, err, strings.TrimSpace(string(out)))
	require.NoError(t, ctx.Err(), "bubble %v hung", args)
	return string(out), err, took
}

func TestIntegration_StuckVM(t *testing.T) {
	requireRealVM(t)
	bin := buildBinary(t)
	proj := scratchProject(t)
	name, err := naming.NameWithPostfix(proj)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = exec.Command("limactl", "stop", "--force", name).Run()
		out, derr := runBubble(t, bin, proj, "destroy")
		t.Logf("teardown: bubble destroy (%v): %s", derr, strings.TrimSpace(out))
		_ = os.RemoveAll(cfg.OutputDir())
		_ = os.RemoveAll(cfg.SandboxDir)
	})
	_, stderr, code := runBubbleRun(t, bin, proj, "", "--", "sh", "-c", "echo keep > agent.txt; sync")
	require.Equal(t, 0, code, stderr)

	recovers := func(t *testing.T) {
		t.Helper()
		require.NoError(t, exec.Command("limactl", "stop", "--force", name).Run())
		out, err, _ := bubbleWithin(t, 2*time.Minute, bin, proj, "run", "--", "cat", "agent.txt")
		require.NoError(t, err)
		require.Contains(t, out, "keep", "the documented recovery must keep the workspace")
	}

	t.Run("Lima is stuck", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join(home, ".lima", name, "ha.pid"))
		require.NoError(t, err)
		pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		require.NoError(t, err)
		require.NoError(t, syscall.Kill(pid, syscall.SIGSTOP))
		defer func() { _ = syscall.Kill(pid, syscall.SIGCONT) }()
		out, err, _ := bubbleWithin(t, 30*time.Second, bin, proj, "run", "--", "true")
		require.Error(t, err)
		require.Contains(t, out, "limactl stop --force "+name)
		recovers(t)
	})

	t.Run("the VM does not answer", func(t *testing.T) {
		out, err := exec.Command("limactl", "shell", name, "--", "sudo", "systemd-run", "--on-active=1", "--timer-property=AccuracySec=100ms", "pkill", "-STOP", "sshd").CombinedOutput()
		require.NoError(t, err, string(out))
		require.Eventually(t, func() bool {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			ping := exec.CommandContext(ctx, "limactl", "shell", name, "--", "true")
			ping.WaitDelay = 100 * time.Millisecond
			return ping.Run() != nil && ctx.Err() != nil
		}, 30*time.Second, 200*time.Millisecond, "the VM never froze")
		status := make(chan string, 1)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 85*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, bin, "status")
			cmd.Dir = proj
			cmd.WaitDelay = time.Second
			said, _ := cmd.CombinedOutput()
			status <- string(said)
		}()
		text, err, took := bubbleWithin(t, 85*time.Second, bin, proj, "run", "--", "true")
		require.Error(t, err)
		require.Contains(t, text, "has not answered for 15s")
		require.Contains(t, text, "limactl stop --force "+name)
		require.Greater(t, took, 50*time.Second)
		require.Contains(t, <-status, "limactl stop --force "+name)
		recovers(t)
	})
}
