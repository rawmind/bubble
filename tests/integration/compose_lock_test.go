//go:build integration

package integration

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/naming"
)

const composeDataManifest = `services:
  db:
    image: alpine:3
    command: ["sh", "-c", "test -e /data/keep && echo SAW-DATA; exec sleep 100000"]
    volumes:
      - ./data:/data
`

func TestIntegration_ComposeUpKeepsResetOut(t *testing.T) {
	requireRealVM(t)
	bin := buildBinary(t)
	proj := scratchProject(t)
	require.NoError(t, os.WriteFile(filepath.Join(proj, "compose.yaml"), []byte(composeDataManifest), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(proj, "data"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(proj, "data", "from-host"), []byte("x\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(proj, "bulk"), 0o755))
	for i := range 2000 {
		require.NoError(t, os.WriteFile(filepath.Join(proj, "bulk", fmt.Sprintf("f%04d", i)), []byte("x\n"), 0o644))
	}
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
	out, err := runBubbleTimeout(t, bin, proj, shellTimeout, "compose", "up")
	require.NoError(t, err, out)
	down := func() {
		out, err := runBubble(t, bin, proj, "compose", "down")
		require.NoError(t, err, out)
	}
	down()

	type result struct {
		out string
		err error
	}
	harmed, refusedByLock := 0, 0
	for gap := 200 * time.Millisecond; gap <= 1100*time.Millisecond; gap += 75 * time.Millisecond {
		_, stderr, code := runBubbleRun(t, bin, proj, "", "--", "sh", "-c", "echo work > data/keep")
		require.Equal(t, 0, code, stderr)
		up := make(chan result, 1)
		started := time.Now()
		go func() {
			out, err := runBubble(t, bin, proj, "compose", "up")
			up <- result{out, err}
		}()
		time.Sleep(gap)
		resetOut, resetErr := runBubble(t, bin, proj, "reset", "--force")
		resetDone := time.Since(started).Round(10 * time.Millisecond)
		upResult := <-up
		upDone := time.Since(started).Round(10 * time.Millisecond)
		logs, _ := vmExec(t, name, "sudo nerdctl logs $(sudo nerdctl ps -q --filter label=com.docker.compose.service=db) 2>&1")
		_, _, kept := runBubbleRun(t, bin, proj, "", "--", "test", "-e", "data/keep")
		lost := strings.Contains(logs, "SAW-DATA") && kept != 0
		t.Logf("gap %s: reset %v (done %s), up %v (done %s), data deleted under the running service: %v; reset said: %.110s", gap, resetErr, resetDone, upResult.err, upDone, lost, strings.TrimSpace(resetOut))
		if lost {
			harmed++
		}
		if upResult.err != nil {
			require.Contains(t, upResult.out, "already setting up", "compose up must not break because of a reset")
		}
		if strings.Contains(resetOut, "just starting") {
			refusedByLock++
		}
		down()
	}
	require.Zero(t, harmed, "reset deleted the data of a service that compose up had just started")
	require.Positive(t, refusedByLock, "no attempt reached the session lock, so this proved nothing")
}
