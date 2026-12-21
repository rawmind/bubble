//go:build integration

package integration

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/naming"
)

func TestIntegration_SessionLock(t *testing.T) {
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

	t.Run("only one of two runs started together goes ahead", func(t *testing.T) {
		refusedByLock := 0
		for _, gap := range []time.Duration{100, 200, 300, 400, 500} {
			var cmds [2]*exec.Cmd
			var errs [2]bytes.Buffer
			for i := range cmds {
				cmds[i] = bubbleRunCmd(bin, proj, "", "--", "sleep", "2")
				cmds[i].Stderr = &errs[i]
				require.NoError(t, cmds[i].Start())
				if i == 0 {
					time.Sleep(gap * time.Millisecond)
				}
			}
			ok := 0
			for i := range cmds {
				if cmds[i].Wait() == nil {
					ok++
				} else {
					require.Regexp(t, "already using|already live|already setting up", errs[i].String())
					if strings.Contains(errs[i].String(), "already using") {
						refusedByLock++
					}
				}
			}
			require.Equal(t, 1, ok, "gap %dms: both runs used one workspace; stderr: %q %q", gap, errs[0].String(), errs[1].String())
		}
		require.Positive(t, refusedByLock, "no attempt reached the session lock, so this proved nothing")
	})

	t.Run("reset never replaces the files of a session that is opening", func(t *testing.T) {
		refusedByLock := 0
		for _, gap := range []time.Duration{100, 200, 300, 400} {
			s := openShell(t, bin, proj)
			time.Sleep(gap * time.Millisecond)
			out, rerr := runBubble(t, bin, proj, "reset", "--force")
			live := len(liveRunContainers(t, name, name))
			t.Logf("gap %dms: reset %v, live right after: %d", gap, rerr, live)
			if rerr == nil {
				require.Zero(t, live, "the session opened while reset was replacing its files")
			} else {
				require.Regexp(t, "is live|just starting|already setting up", out)
				if strings.Contains(out, "just starting") {
					refusedByLock++
				}
			}
			s.runUntilReady(t, "echo RE''ADY")
			_, err := io.WriteString(s.pty, "exit 0\n")
			require.NoError(t, err)
			require.Equal(t, 0, s.wait(t))
		}
		require.Positive(t, refusedByLock, "no attempt reached the session lock, so this proved nothing")
	})

	t.Run("a shell can still join a live run", func(t *testing.T) {
		run := bubbleRunCmd(bin, proj, "", "--", "sleep", "8")
		require.NoError(t, run.Start())
		require.Eventually(t, func() bool { return len(liveRunContainers(t, name, name)) == 1 }, time.Minute, 200*time.Millisecond)
		s := openShell(t, bin, proj)
		s.runUntilReady(t, "echo RE''ADY")
		require.Len(t, liveRunContainers(t, name, name), 2)
		_, err := io.WriteString(s.pty, "exit 0\n")
		require.NoError(t, err)
		require.Equal(t, 0, s.wait(t))
		require.NoError(t, run.Wait())
	})
}
