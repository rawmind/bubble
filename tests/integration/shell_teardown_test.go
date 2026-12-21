//go:build integration

package integration

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/naming"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type liveShell struct {
	cmd    *exec.Cmd
	pty    *os.File
	out    *syncBuffer
	closed chan struct{}
}

func openShell(t *testing.T, bin, proj string) *liveShell {
	t.Helper()
	return openShellTo(t, bin, proj, nil)
}

func openShellTo(t *testing.T, bin, proj string, stdout *os.File) *liveShell {
	t.Helper()
	cmd := exec.Command(bin, "shell")
	if stdout != nil {
		cmd.Stdout = stdout
	}
	cmd.Dir = proj
	cmd.Env = os.Environ()
	ptmx, err := pty.Start(cmd)
	require.NoError(t, err)
	s := &liveShell{cmd: cmd, pty: ptmx, out: &syncBuffer{}, closed: make(chan struct{})}
	go func() {
		_, _ = io.Copy(s.out, ptmx)
		close(s.closed)
	}()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return s
}

func (s *liveShell) runUntilReady(t *testing.T, script string) {
	t.Helper()
	if _, err := io.WriteString(s.pty, script+"\n"); err != nil {
		<-s.closed
		t.Fatalf("the session ended before it was ready: %v; output: %q", err, s.out.String())
	}
	require.Eventually(t, func() bool { return strings.Contains(s.out.String(), "READY\r") }, 3*time.Minute, 100*time.Millisecond,
		"the session never got ready")
	time.Sleep(300 * time.Millisecond)
}

func (s *liveShell) closeTerminal(t *testing.T) {
	t.Helper()
	_, err := io.WriteString(s.pty, "\n")
	require.NoError(t, err)
	_ = s.pty.Close()
	select {
	case <-s.closed:
	case <-time.After(10 * time.Second):
		t.Fatal("the test still holds the terminal open")
	}
}

func (s *liveShell) wait(t *testing.T) int {
	t.Helper()
	done := make(chan struct{})
	go func() { _ = s.cmd.Wait(); close(done) }()
	select {
	case <-done:
		return s.cmd.ProcessState.ExitCode()
	case <-time.After(time.Minute):
		t.Fatalf("bubble shell did not exit; output: %q", s.out.String())
		return 0
	}
}

func TestIntegration_ShellTeardown(t *testing.T) {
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

	t.Run("exit code passes through and nothing is left", func(t *testing.T) {
		for script, want := range map[string]int{"exit 0": 0, "exit 7": 7} {
			s := openShell(t, bin, proj)
			s.runUntilReady(t, "echo RE''ADY")
			start := time.Now()
			_, err := io.WriteString(s.pty, script+"\n")
			require.NoError(t, err)
			require.Equal(t, want, s.wait(t), s.out.String())
			t.Logf("%s took %s", script, time.Since(start).Round(10*time.Millisecond))
			require.Empty(t, liveRunContainers(t, name, name))
		}
	})

	const stubborn = "trap '' HUP TERM INT; echo RE''ADY; while :; do sleep 1; done"
	cases := []struct {
		name, script string
		end          func(*testing.T, *liveShell)
		code         int
	}{
		{"closing the terminal at the prompt", "echo RE''ADY", func(t *testing.T, s *liveShell) { s.closeTerminal(t) }, -1},
		{"closing the terminal over a stubborn command", stubborn, func(t *testing.T, s *liveShell) { s.closeTerminal(t) }, -1},
		{"SIGHUP", "echo RE''ADY; sleep 900", func(t *testing.T, s *liveShell) { require.NoError(t, s.cmd.Process.Signal(syscall.SIGHUP)) }, 129},
		{"SIGTERM", stubborn, func(t *testing.T, s *liveShell) { require.NoError(t, s.cmd.Process.Signal(syscall.SIGTERM)) }, 143},
	}
	for _, tc := range cases {
		t.Run(tc.name+" leaves no container", func(t *testing.T) {
			t.Cleanup(func() {
				for _, c := range liveRunContainers(t, name, name) {
					_ = exec.Command("limactl", "shell", name, "--", "sudo", "nerdctl", "rm", "-f", c).Run()
				}
			})
			s := openShell(t, bin, proj)
			s.runUntilReady(t, tc.script)
			require.Len(t, liveRunContainers(t, name, name), 1)
			start := time.Now()
			tc.end(t, s)
			code := s.wait(t)
			t.Logf("exit %d after %s", code, time.Since(start).Round(10*time.Millisecond))
			if tc.code >= 0 {
				require.Equal(t, tc.code, code, s.out.String())
			}
			time.Sleep(3 * time.Second)
			require.Empty(t, liveRunContainers(t, name, name), "the session's container is still running in the VM")
		})
	}

	t.Run("a reader of its output that goes away leaves no container", func(t *testing.T) {
		reader, writer, err := os.Pipe()
		require.NoError(t, err)
		s := openShellTo(t, bin, proj, writer)
		require.NoError(t, writer.Close())
		require.Eventually(t, func() bool { return len(liveRunContainers(t, name, name)) == 1 }, time.Minute, 200*time.Millisecond)
		require.NoError(t, reader.Close())
		_, err = io.WriteString(s.pty, "echo more\n")
		require.NoError(t, err)
		require.Greater(t, s.wait(t), 0, "bubble must exit by itself, not be killed by SIGPIPE")
		require.Empty(t, liveRunContainers(t, name, name))
	})

	t.Run("the detach keys do not end the session", func(t *testing.T) {
		s := openShell(t, bin, proj)
		s.runUntilReady(t, "echo RE''ADY")
		_, err := io.WriteString(s.pty, "\x10\x11")
		require.NoError(t, err)
		time.Sleep(time.Second)
		_, err = io.WriteString(s.pty, "\x03")
		require.NoError(t, err)
		time.Sleep(300 * time.Millisecond)
		_, err = io.WriteString(s.pty, " \n")
		require.NoError(t, err)
		_, err = io.WriteString(s.pty, "echo STILL''HERE; exit 0\n")
		require.NoError(t, err)
		require.Equal(t, 0, s.wait(t))
		require.Contains(t, s.out.String(), "STILLHERE")
		require.Empty(t, liveRunContainers(t, name, name))
	})

	t.Run("ending one session leaves the other running", func(t *testing.T) {
		first := openShell(t, bin, proj)
		first.runUntilReady(t, "echo RE''ADY")
		second := openShell(t, bin, proj)
		second.runUntilReady(t, "echo RE''ADY")
		require.Len(t, liveRunContainers(t, name, name), 2)
		require.NoError(t, first.cmd.Process.Signal(syscall.SIGTERM))
		first.wait(t)
		require.Len(t, liveRunContainers(t, name, name), 1)
		_, err := io.WriteString(second.pty, "echo STILL''HERE; exit 0\n")
		require.NoError(t, err)
		require.Equal(t, 0, second.wait(t))
		require.Contains(t, second.out.String(), "STILLHERE")
	})
}
