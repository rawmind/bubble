//go:build integration

package integration

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/naming"
)

const sharedNameManifest = `services:
  db:
    image: alpine:3
    container_name: shared-db
    command: ["sleep", "3600"]
`

func TestIntegration_SharedContainerNameClash(t *testing.T) {
	requireRealVM(t)
	bin := buildBinary(t)
	var projects []string
	for range 2 {
		proj := scratchProject(t)
		require.NoError(t, os.WriteFile(filepath.Join(proj, "compose.yaml"), []byte(sharedNameManifest), 0o644))
		projects = append(projects, proj)
	}
	t.Cleanup(func() {
		for _, proj := range projects {
			out, err := runBubble(t, bin, proj, "compose", "down")
			t.Logf("teardown: compose down (%v): %s", err, strings.TrimSpace(out))
			name, _ := naming.NameWithPostfix(proj)
			cfg, _ := config.New(name)
			_ = os.RemoveAll(cfg.SandboxDir)
		}
		destroySharedBestEffort(t, bin, projects[0])
	})
	for _, proj := range projects {
		t.Logf("bind: %s", strings.TrimSpace(enterSharedShell(t, bin, proj, "true")))
	}
	nameA, err := naming.NameWithPostfix(projects[0])
	require.NoError(t, err)

	upA, err := runBubbleTimeout(t, bin, projects[0], shellTimeout, "compose", "up")
	require.NoError(t, err, upA)
	startedA := containerStartedAt(t, "shared-db")

	upB, err := runBubbleTimeout(t, bin, projects[1], shellTimeout, "compose", "up")
	t.Logf("second compose up (%v): %s", err, upB)
	require.Error(t, err, "the second stack must not start")
	require.Contains(t, upB, `"shared-db"`, "the refusal must name the clashing container_name")
	require.Contains(t, upB, nameA, "the refusal must name the project that holds it")
	require.Equal(t, startedA, containerStartedAt(t, "shared-db"), "the other project's container must not be replaced")

	_, err = runBubble(t, bin, projects[0], "compose", "down")
	require.NoError(t, err)
	upB, err = runBubbleTimeout(t, bin, projects[1], shellTimeout, "compose", "up")
	require.NoError(t, err, "once the name is free the second stack starts: %s", upB)
}

func containerStartedAt(t *testing.T, name string) string {
	t.Helper()
	out, err := exec.Command("limactl", "shell", "bubble-shared", "--", "sudo", "nerdctl", "inspect", "--format", "{{.State.Status}} {{.State.StartedAt}} {{.Id}}", name).CombinedOutput()
	require.NoError(t, err, string(out))
	return strings.TrimSpace(string(out))
}

func TestIntegration_ResetNamesALeftoverContainer(t *testing.T) {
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
	_, stderr, code := runBubbleRun(t, bin, proj, "", "--", "true")
	require.Equal(t, 0, code, stderr)

	cmd := bubbleRunCmd(bin, proj, "", "--no-sync", "--", "sleep", "600")
	require.NoError(t, cmd.Start())
	require.Eventually(t, func() bool { return len(liveRunContainers(t, name, name)) == 1 }, 3*time.Minute, time.Second)
	leftover := liveRunContainers(t, name, name)[0]
	require.NoError(t, cmd.Process.Signal(syscall.SIGKILL))
	_ = cmd.Wait()
	time.Sleep(3 * time.Second)
	require.Equal(t, []string{leftover}, liveRunContainers(t, name, name), "killing bubble with SIGKILL leaves its container")

	out, err := runBubble(t, bin, proj, "reset", "--force")
	t.Logf("reset: %s", out)
	require.Error(t, err)
	require.Contains(t, out, leftover, "the refusal must name the container that keeps the reset out")
	removal := "limactl shell " + name + " -- sudo nerdctl rm -f " + leftover
	require.Contains(t, out, removal)

	rm := exec.Command("sh", "-c", removal)
	rmOut, err := rm.CombinedOutput()
	require.NoError(t, err, string(rmOut))
	out, err = runBubble(t, bin, proj, "reset", "--force")
	require.NoError(t, err, "after removing the container the reset goes ahead: %s", out)
}
