package integration

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/stretchr/testify/require"
)

const shellTimeout = 12 * time.Minute
const exportTimeout = 5 * time.Minute

func buildBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "bubble")
	cmd := exec.Command("go", "build", "-o", bin, "./cmd/bubble")
	cmd.Dir = repoRoot(t)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "building bubble binary: %s", out)
	return bin
}

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	require.NoError(t, err)
	return filepath.Clean(filepath.Join(wd, "..", ".."))
}

func runBubble(t *testing.T, bin, projectDir string, args ...string) (string, error) {
	t.Helper()
	return runBubbleTimeout(t, bin, projectDir, exportTimeout, args...)
}

func runBubbleTimeout(t *testing.T, bin, projectDir string, timeout time.Duration, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = projectDir
	cmd.Env = os.Environ()

	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf

	require.NoError(t, cmd.Start())
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err := <-done:
		return buf.String(), err
	case <-time.After(timeout):
		_ = cmd.Process.Kill()
		t.Fatalf("bubble %v timed out after %s; output:\n%s", args, timeout, buf.String())
		return buf.String(), nil
	}
}


func destroySharedBestEffort(t *testing.T, bin, projectDir string) {
	t.Helper()

	cmd := exec.Command(bin, "destroy", "--shared")
	cmd.Dir = projectDir
	cmd.Env = os.Environ()
	cmd.Stdin = strings.NewReader("y\n")

	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf

	if err := cmd.Start(); err != nil {
		t.Logf("teardown: could not start bubble destroy --shared: %v", err)
		return
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err := <-done:
		t.Logf("teardown: bubble destroy --shared (err=%v): %s", err, strings.TrimSpace(buf.String()))
	case <-time.After(exportTimeout):
		_ = cmd.Process.Kill()
		t.Logf("teardown: bubble destroy --shared timed out after %s: %s", exportTimeout, strings.TrimSpace(buf.String()))
	}
}

func enterShell(t *testing.T, bin, projectDir, script string) string {
	t.Helper()
	return enterShellWithArgs(t, bin, projectDir, script)
}

func enterSharedShell(t *testing.T, bin, projectDir, script string) string {
	t.Helper()
	return enterShellWithArgs(t, bin, projectDir, script, "--shared")
}

func enterShellWithArgs(t *testing.T, bin, projectDir, script string, extraArgs ...string) string {
	t.Helper()

	cmd := exec.Command(bin, append([]string{"shell"}, extraArgs...)...)
	cmd.Dir = projectDir
	cmd.Env = os.Environ()

	ptmx, err := pty.Start(cmd)
	require.NoError(t, err, "starting bubble shell under a pty")
	defer func() { _ = ptmx.Close() }()

	var buf bytes.Buffer
	copied := make(chan struct{})
	go func() {
		_, _ = io.Copy(&buf, ptmx)
		close(copied)
	}()

	_, _ = io.WriteString(ptmx, script+"\nexit\n")

	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()

	select {
	case <-waited:
		<-copied
	case <-time.After(shellTimeout):
		_ = cmd.Process.Kill()
		<-copied
		t.Fatalf("bubble shell timed out after %s; captured output:\n%s", shellTimeout, buf.String())
	}

	return buf.String()
}



func okSignal(tag string) (snippet, want string) {
	want = "BUBBLE" + tag
	snippet = `printf '%s\n' "BUBBLE""` + tag + `"`
	return snippet, want
}

func hostGit(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	full := append([]string{"-C", dir}, args...)
	cmd := exec.Command("git", full...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=bubble-test", "GIT_AUTHOR_EMAIL=bubble-test@example.com",
		"GIT_COMMITTER_NAME=bubble-test", "GIT_COMMITTER_EMAIL=bubble-test@example.com",
	)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func scratchProject(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err, "resolving scratch project symlinks so its VM name matches the binary's os.Getwd-derived name")
	initScratchProject(t, dir)
	return dir
}

func initScratchProject(t *testing.T, dir string) {
	t.Helper()
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "commit.gpgsign", "false"},
	} {
		out, err := hostGit(t, dir, args...)
		require.NoError(t, err, "git %v: %s", args, out)
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "README-scratch.txt"), []byte("bubble integration scratch project\n"), 0o644))
	out, err := hostGit(t, dir, "add", "-A")
	require.NoError(t, err, out)
	out, err = hostGit(t, dir, "commit", "-q", "-m", "scratch base")
	require.NoError(t, err, out)
}


func requireRealVM(t *testing.T) {
	t.Helper()
	if os.Getenv("BUBBLE_TEST_REAL_VM") == "" {
		t.Skip("set BUBBLE_TEST_REAL_VM=1 to run — these tests create and destroy a real Lima VM sandbox")
	}
	if _, err := exec.LookPath("limactl"); err != nil {
		t.Skip("limactl not found on PATH; skipping real-sandbox integration test")
	}
}