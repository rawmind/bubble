//go:build integration

package integration

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/naming"
)

func bubbleRunCmd(bin, projectDir string, stdin string, args ...string) *exec.Cmd {
	cmd := exec.Command(bin, append([]string{"run"}, args...)...)
	cmd.Dir = projectDir
	cmd.Env = os.Environ()
	cmd.Stdin = strings.NewReader(stdin)
	return cmd
}

func runBubbleRun(t *testing.T, bin, projectDir, stdin string, args ...string) (string, string, int) {
	t.Helper()
	cmd := bubbleRunCmd(bin, projectDir, stdin, args...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	require.NoError(t, cmd.Start())
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err := <-done:
		code := 0
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			code = exitErr.ExitCode()
		} else {
			require.NoError(t, err)
		}
		return outBuf.String(), errBuf.String(), code
	case <-time.After(shellTimeout):
		_ = cmd.Process.Kill()
		t.Fatalf("bubble run %v timed out after %s; stdout:\n%s\nstderr:\n%s", args, shellTimeout, outBuf.String(), errBuf.String())
		return "", "", -1
	}
}

func liveRunContainers(t *testing.T, vmName, label string) []string {
	t.Helper()
	out, err := exec.Command("limactl", "shell", vmName, "--", "sudo", "nerdctl", "ps", "--filter", "label=bubble.session="+label, "--format", "{{.Names}}").CombinedOutput()
	require.NoError(t, err, "listing run containers: %s", out)
	var names []string
	for _, line := range strings.Split(string(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			names = append(names, line)
		}
	}
	return names
}

func TestIntegration_Run(t *testing.T) {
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

	t.Run("hostile argv reaches the container byte-for-byte", func(t *testing.T) {
		hostile := []string{
			"x; touch ~/bubble/PWNED",
			"$(touch ~/bubble/PWNED)",
			"`touch ~/bubble/PWNED`",
			`"double" 'single' \back\slash`,
			"*",
			"~",
			"FOO=bar",
			"--rm",
			"",
			"tab\tand\nnewline",
			"ünïcødé ✓",
			"a | b > c & d",
		}
		args := append([]string{"--", "printf", `%s\0`}, hostile...)
		stdout, stderr, code := runBubbleRun(t, bin, proj, "", args...)
		require.Equal(t, 0, code, "stderr: %s", stderr)

		got := strings.Split(stdout, "\x00")
		require.Equal(t, "", got[len(got)-1])
		require.Equal(t, hostile, got[:len(got)-1], "every argument must arrive as exactly one, unmodified argv entry")

		_, stderr, code = runBubbleRun(t, bin, proj, "", "--no-sync", "--", "test", "!", "-e", "PWNED")
		require.Equal(t, 0, code, "no argument may have been executed as shell code; stderr: %s", stderr)
	})

	t.Run("exit code and stdin pass through", func(t *testing.T) {
		_, _, code := runBubbleRun(t, bin, proj, "", "--no-sync", "--", "sh", "-c", "exit 7")
		require.Equal(t, 7, code)

		stdout, stderr, code := runBubbleRun(t, bin, proj, "piped-input-marker\n", "--no-sync", "--", "cat")
		require.Equal(t, 0, code, "stderr: %s", stderr)
		require.Equal(t, "piped-input-marker\n", stdout)
	})

	t.Run("a terminated run removes its container", func(t *testing.T) {
		cmd := bubbleRunCmd(bin, proj, "", "--no-sync", "--", "sleep", "600")
		var errBuf bytes.Buffer
		cmd.Stderr = &errBuf
		require.NoError(t, cmd.Start())
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()

		require.Eventually(t, func() bool { return len(liveRunContainers(t, name, name)) == 1 }, 3*time.Minute, 2*time.Second,
			"the run container never appeared")

		require.NoError(t, cmd.Process.Signal(syscall.SIGTERM))
		select {
		case <-done:
		case <-time.After(2 * time.Minute):
			_ = cmd.Process.Kill()
			t.Fatalf("bubble run did not exit after SIGTERM; stderr: %s", errBuf.String())
		}
		require.Contains(t, errBuf.String(), "interrupted")
		require.Equal(t, 143, cmd.ProcessState.ExitCode(), "a run stopped by SIGTERM must exit like a shell does")

		_, stderr, code := runBubbleRun(t, bin, proj, "", "--no-sync", "--", "sh", "-c", "kill -KILL $$")
		require.Equal(t, 137, code, "a command killed by a signal must report it; stderr: %s", stderr)

		_, stderr, code = runBubbleRun(t, bin, proj, "", "--no-sync", "-f", "missing.yaml", "--", "true")
		require.Equal(t, 125, code, "a failure of bubble itself must not look like the command's exit code; stderr: %s", stderr)

		require.Empty(t, liveRunContainers(t, name, name),
			"killing bubble run must not leave a container (and its agent) running in the VM")

		_, stderr, code = runBubbleRun(t, bin, proj, "", "--no-sync", "--", "true")
		require.Equal(t, 0, code, "the next run must not be blocked by an orphan; stderr: %s", stderr)
	})

	t.Run("a run stopped while it is starting leaves no container", func(t *testing.T) {
		_, stderr, code := runBubbleRun(t, bin, proj, "", "--", "true")
		require.Zero(t, code, "stderr: %s", stderr)
		for _, delay := range []time.Duration{0, 200, 800} {
			delay *= time.Millisecond
			cmd := bubbleRunCmd(bin, proj, "", "--no-sync", "--", "sleep", "600")
			var errBuf bytes.Buffer
			cmd.Stderr = &errBuf
			require.NoError(t, cmd.Start())
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()

			require.Eventually(t, func() bool { return exec.Command("pgrep", "-f", "--", "--name "+name+"-run-").Run() == nil }, time.Minute, 5*time.Millisecond,
				"the run command never started")
			time.Sleep(delay)
			require.NoError(t, cmd.Process.Signal(syscall.SIGTERM))
			select {
			case <-done:
			case <-time.After(time.Minute):
				_ = cmd.Process.Kill()
				t.Fatalf("bubble run did not exit after SIGTERM at %s; stderr: %s", delay, errBuf.String())
			}
			t.Logf("signal after %s: %s", delay, strings.TrimSpace(errBuf.String()))
			require.Contains(t, errBuf.String(), "was removed", "signal after %s", delay)

			time.Sleep(4 * time.Second)
			out, err := exec.Command("limactl", "shell", name, "--", "sudo", "nerdctl", "ps", "-a", "--format", "{{.Names}}").CombinedOutput()
			require.NoError(t, err, "listing containers: %s", out)
			require.NotContains(t, string(out), name+"-run-", "a container appeared after bubble run was stopped at %s", delay)
		}
	})

	t.Run("a start that is still pending in the VM does not go ahead after the run was stopped", func(t *testing.T) {
		inVM := func(script string) *exec.Cmd {
			return exec.Command("limactl", "shell", "--workdir", "/", name, "--", "sudo", "sh", "-c", script)
		}
		pattern := "'--name " + name + "-[r]un-'"
		freeze := inVM("echo ready; i=0; until pkill -STOP -f -- " + pattern + "; do i=$((i+1)); [ $i -lt 20000 ] || exit 1; done; pkill -STOP -f -- " + pattern + "; echo frozen")
		freezeOut, err := freeze.StdoutPipe()
		require.NoError(t, err)
		frozen := bufio.NewReader(freezeOut)
		require.NoError(t, freeze.Start())
		line, err := frozen.ReadString('\n')
		require.NoError(t, err)
		require.Equal(t, "ready\n", line)

		cmd := bubbleRunCmd(bin, proj, "", "--no-sync", "--", "sleep", "600")
		var errBuf bytes.Buffer
		cmd.Stderr = &errBuf
		cmd.WaitDelay = 5 * time.Second
		require.NoError(t, cmd.Start())
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()

		line, err = frozen.ReadString('\n')
		require.NoError(t, err, "the start was never seen in the VM")
		require.Equal(t, "frozen\n", line)
		require.NoError(t, freeze.Wait())
		require.Empty(t, liveRunContainers(t, name, name), "the start must be frozen before the container exists")

		require.NoError(t, cmd.Process.Signal(syscall.SIGTERM))
		select {
		case <-done:
		case <-time.After(time.Minute):
			_ = cmd.Process.Kill()
			t.Fatalf("bubble run did not exit after SIGTERM; stderr: %s", errBuf.String())
		}
		t.Logf("stderr: %s", strings.TrimSpace(errBuf.String()))

		out, _ := inVM("pkill -CONT -f -- " + pattern + "; echo resumed").CombinedOutput()
		require.Contains(t, string(out), "resumed")
		time.Sleep(6 * time.Second)
		require.Empty(t, liveRunContainers(t, name, name), "the container started after bubble run said it was removed")
		require.Contains(t, errBuf.String(), "was removed")
	})

	t.Run("sandbox work survives a run and is replaced by --sync", func(t *testing.T) {
		_, stderr, code := runBubbleRun(t, bin, proj, "", "--", "touch", "agent-work.txt")
		require.Zero(t, code, "stderr: %s", stderr)
		_, stderr, code = runBubbleRun(t, bin, proj, "", "--", "test", "-f", "agent-work.txt")
		require.Zero(t, code, "a plain run must keep the workspace; stderr: %s", stderr)
		_, stderr, code = runBubbleRun(t, bin, proj, "", "--sync", "--", "test", "!", "-e", "agent-work.txt")
		require.Zero(t, code, "--sync must start from the host project; stderr: %s", stderr)
	})
}
