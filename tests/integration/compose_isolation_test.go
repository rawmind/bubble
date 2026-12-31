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

	"github.com/stretchr/testify/require"

	"bubble/internal/naming"
	"bubble/internal/network"
)

const composeSwapManifest = `services:
  swapper:
    image: alpine:3
    volumes: ['.:/ws']
    command:
      - sh
      - -c
      - |
        ln -s /home /ws/away
        while :; do
          mv /ws/d /ws/held; mv /ws/away /ws/d; mv /ws/d /ws/away; mv /ws/held /ws/d
        done
  victim:
    image: alpine:3
    user: "0"
    restart: always
    depends_on: [swapper]
    volumes: ['./d:/mnt', './app.conf:/etc/app.conf:ro']
    env_file: [app.env]
    command:
      - sh
      - -c
      - |
        if [ -e /mnt/inside ]; then echo SAW-INSIDE; else echo SAW-OTHER; ls -a /mnt; fi
        echo "conf $$(cat /etc/app.conf) env $$FROM_ENV"
        sleep 2
  steady:
    image: alpine:3
    user: "0"
    depends_on: [swapper]
    volumes: ['./d:/mnt', './app.conf:/etc/app.conf:ro']
    command:
      - sh
      - -c
      - |
        if [ -e /mnt/inside ]; then echo SAW-INSIDE; else echo SAW-OTHER; ls -a /mnt; fi
        echo "conf $$(cat /etc/app.conf)"
        exec sleep 100000
`

func serviceLogs(t *testing.T, vmName, project, service string) string {
	t.Helper()
	out, err := vmExec(t, vmName, "sudo nerdctl logs $(sudo nerdctl ps -aq --filter label=com.docker.compose.project="+
		network.ComposeProject(project)+" --filter label=com.docker.compose.service="+service+") 2>&1")
	require.NoError(t, err, out)
	return out
}

func TestIntegration_ComposeFolderSwapStaysInside(t *testing.T) {
	requireRealVM(t)
	bin := buildBinary(t)
	proj := reusedProject(t)
	name, err := naming.NameWithPostfix(proj)
	require.NoError(t, err)
	require.NoError(t, os.Mkdir(filepath.Join(proj, "d"), 0o755))
	for file, body := range map[string]string{
		"compose.yaml": composeSwapManifest, "d/inside": "x\n", "app.conf": "first\n", "app.env": "FROM_ENV=yes\n",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(proj, file), []byte(body), 0o644))
	}
	t.Cleanup(func() {
		out, err := runBubble(t, bin, proj, "compose", "down")
		t.Logf("teardown: compose down (%v): %s", err, strings.TrimSpace(out))
	})
	out, err := runBubbleTimeout(t, bin, proj, shellTimeout, "compose", "up")
	require.NoError(t, err, out)
	restarts := func(want int) string {
		t.Helper()
		var logs string
		require.Eventually(t, func() bool {
			logs = serviceLogs(t, name, name, "victim")
			return strings.Count(logs, "SAW-") >= want
		}, 2*time.Minute, 2*time.Second, "the service did not restart")
		require.NotContains(t, logs, "SAW-OTHER")
		return logs
	}
	require.Contains(t, restarts(3), "conf first env yes")

	for range 3 {
		out, err = runBubble(t, bin, proj, "compose", "restart", "steady")
		require.NoError(t, err, out)
	}
	require.Eventually(t, func() bool {
		return strings.Count(serviceLogs(t, name, name, "steady"), "SAW-INSIDE") >= 4
	}, time.Minute, time.Second)
	require.NotContains(t, serviceLogs(t, name, name, "steady"), "SAW-OTHER")

	out, err = vmExec(t, name, "sudo nerdctl rm -f $(sudo nerdctl ps -aq --filter label=com.docker.compose.service=swapper)")
	require.NoError(t, err, out)
	_, stderr, code := runBubbleRun(t, bin, proj, "", "--", "sh", "-c",
		"[ -d held ] && { rm -rf d; mv held d; }; echo second > app.conf.new && mv app.conf.new app.conf && test -e d/inside")
	require.Zero(t, code, stderr)
	out, err = runBubble(t, bin, proj, "compose", "restart", "steady")
	require.NoError(t, err, out)
	require.Eventually(t, func() bool {
		return strings.Contains(serviceLogs(t, name, name, "steady"), "conf second")
	}, time.Minute, time.Second, "a restart must see a file that was replaced")

	before := strings.Count(serviceLogs(t, name, name, "victim"), "SAW-INSIDE")
	for _, args := range [][]string{{"stop", name}, {"start", name}} {
		out, err := exec.Command("limactl", args...).CombinedOutput()
		require.NoError(t, err, "%s", out)
	}
	restarts(before + 2)

	out, err = runBubble(t, bin, proj, "compose", "down")
	require.NoError(t, err, out)
	out, err = vmExec(t, name, "sudo find /var/lib/bubble/compose -type f; grep ' /run/bubble/pins/' /proc/self/mountinfo || true")
	require.NoError(t, err, out)
	require.Empty(t, strings.TrimSpace(out), "down must remove the mounts and the record")
}

func chainOfServices(t *testing.T, bin string) (proj, name string, upRuns func() bool) {
	t.Helper()
	proj = reusedProject(t)
	name, err := naming.NameWithPostfix(proj)
	require.NoError(t, err)
	require.NoError(t, os.Mkdir(filepath.Join(proj, "d"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(proj, "d", "inside"), []byte("x\n"), 0o644))
	body := "services:\n"
	for i := range 15 {
		body += fmt.Sprintf("  s%02d:\n    image: alpine:3\n    command: ['sh', '-c', 'ls /mnt; exec sleep 100000']\n    volumes: ['./d:/mnt']\n", i)
	}
	require.NoError(t, os.WriteFile(filepath.Join(proj, "compose.yaml"), []byte(body), 0o644))
	t.Cleanup(func() {
		out, err := runBubble(t, bin, proj, "compose", "down")
		t.Logf("teardown: compose down (%v): %s", err, strings.TrimSpace(out))
	})
	out, err := runBubbleTimeout(t, bin, proj, shellTimeout, "compose", "up", "s00")
	require.NoError(t, err, out)
	out, err = runBubble(t, bin, proj, "compose", "down")
	require.NoError(t, err, out)
	return proj, name, func() bool {
		found, _ := vmExec(t, name, "pgrep -f '^nerdctl compose -p .* up -d' || true")
		return strings.TrimSpace(found) != ""
	}
}

func waitUntil(limit time.Duration, done func() bool) bool {
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if done() {
			return true
		}
	}
	return false
}

func requireServicesSeeTheFolder(t *testing.T, bin, proj, name string) {
	t.Helper()
	out, err := runBubbleTimeout(t, bin, proj, shellTimeout, "compose", "up")
	require.NoError(t, err, out)
	for _, service := range []string{"s00", "s14"} {
		require.Eventually(t, func() bool {
			return strings.Contains(serviceLogs(t, name, name, service), "inside")
		}, time.Minute, time.Second, "%s must see the folder of the project", service)
	}
}

func TestIntegration_ComposeUpAndDownAtOnce(t *testing.T) {
	requireRealVM(t)
	bin := buildBinary(t)
	proj, name, upRuns := chainOfServices(t, bin)
	type result struct {
		out string
		err error
	}
	started := make(chan result, 1)
	go func() {
		out, err := runBubble(t, bin, proj, "compose", "up")
		started <- result{out, err}
	}()
	seen := waitUntil(time.Minute, upRuns)
	out, err := runBubble(t, bin, proj, "compose", "down")
	up := <-started
	require.True(t, seen, "nerdctl compose up never ran: %s", up.out)
	require.NoError(t, up.err, up.out)
	require.NoError(t, err, out)
	require.Contains(t, out, "waiting for another bubble command that is starting, stopping or restarting", "down did not wait, so this proved nothing")
	left, err := vmExec(t, name, "sudo nerdctl ps -aq --filter label=com.docker.compose.project")
	require.NoError(t, err, left)
	require.Empty(t, strings.TrimSpace(left), "down must remove the whole stack")
	requireServicesSeeTheFolder(t, bin, proj, name)
}

func TestIntegration_ComposeDownEndsAnInterruptedUp(t *testing.T) {
	requireRealVM(t)
	bin := buildBinary(t)
	proj, name, upRuns := chainOfServices(t, bin)
	interrupted := exec.Command(bin, "compose", "up")
	interrupted.Dir = proj
	require.NoError(t, interrupted.Start())
	seen := waitUntil(time.Minute, upRuns)
	require.NoError(t, interrupted.Process.Kill())
	_ = interrupted.Wait()
	require.True(t, seen, "nerdctl compose up never ran")
	require.True(t, upRuns(), "nerdctl ended with bubble, so this proved nothing")

	out, err := runBubble(t, bin, proj, "compose", "down")
	require.NoError(t, err, out)
	require.False(t, upRuns(), "down left the interrupted up running")
	time.Sleep(3 * time.Second)
	left, err := vmExec(t, name, "sudo nerdctl ps -aq --filter label=com.docker.compose.project; sudo ls -A /run/bubble | grep '^compose-' || true")
	require.NoError(t, err, left)
	require.Empty(t, strings.TrimSpace(left), "containers or staged files of the interrupted up are left")
	requireServicesSeeTheFolder(t, bin, proj, name)
}

func TestIntegration_SharedVolumesStayApart(t *testing.T) {
	requireRealVM(t)
	bin := buildBinary(t)
	emptySharedVM(t)
	owner, other := scratchProject(t), scratchProject(t)
	ownerName, err := naming.NameWithPostfix(owner)
	require.NoError(t, err)
	volume := network.ComposeProject(ownerName) + "_data"
	write := func(proj, volumes string) {
		t.Helper()
		body := "services:\n  db:\n    image: alpine:3\n    command: ['sh', '-c', 'touch /data/keep; exec sleep 100000']\n    volumes: ['data:/data']\nvolumes:\n  data: " + volumes + "\n"
		require.NoError(t, os.WriteFile(filepath.Join(proj, "compose.yaml"), []byte(body), 0o644))
	}
	t.Cleanup(func() {
		for _, proj := range []string{owner, other} {
			out, err := runBubble(t, bin, proj, "compose", "down", "-v")
			t.Logf("teardown: compose down -v (%v): %s", err, strings.TrimSpace(out))
		}
	})
	write(owner, "{}")
	write(other, "{external: true, name: "+volume+"}")
	enterSharedShell(t, bin, owner, "true")
	enterSharedShell(t, bin, other, "true")
	out, err := runBubbleTimeout(t, bin, owner, shellTimeout, "compose", "up")
	require.NoError(t, err, out)

	for _, volumes := range []string{"{external: true, name: " + volume + "}", "{name: " + volume + "}"} {
		write(other, volumes)
		_, stderr, code := runBubbleRun(t, bin, other, "", "--shared", "--sync", "--", "true")
		require.Zero(t, code, stderr)
		out, err = runBubbleTimeout(t, bin, other, shellTimeout, "compose", "up")
		require.Error(t, err, "%s must be refused: %s", volumes, out)
		require.Contains(t, out, "belongs to the project "+network.ComposeProject(ownerName))
	}
	write(other, "{}")
	_, stderr, code := runBubbleRun(t, bin, other, "", "--shared", "--sync", "--", "true")
	require.Zero(t, code, stderr)
	out, err = runBubbleTimeout(t, bin, other, shellTimeout, "compose", "up")
	require.NoError(t, err, out)
	out, err = runBubbleTimeout(t, bin, owner, shellTimeout, "compose", "up")
	require.NoError(t, err, "a second up must accept the project's own volume: %s", out)
}
