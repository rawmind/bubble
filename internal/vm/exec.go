package vm

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"time"
)

const defaultSubprocessTimeout = 8 * time.Minute

var setupSink io.Writer

func runStreaming(cmd *exec.Cmd, sink io.Writer) ([]byte, error) {
	var buf bytes.Buffer
	var w io.Writer = &buf
	if sink != nil {
		w = io.MultiWriter(sink, &buf)
	}
	cmd.Stdout = w
	cmd.Stderr = w
	err := cmd.Run()
	return buf.Bytes(), err
}

var runCreate = func(name string, yamlDoc []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "limactl", "create", "-y", "--name="+name, "-")
	cmd.Stdin = bytes.NewReader(yamlDoc)
	slog.Debug("exec", "argv", cmd.Args)
	return runStreaming(cmd, setupSink)
}

var runStart = func(name string, timeout string) ([]byte, error) {
	cmd := exec.Command("limactl", "start", "--timeout", timeout, name)
	slog.Debug("exec", "argv", cmd.Args)
	return runStreaming(cmd, setupSink)
}

var runShellExec = func(name string, args ...string) ([]byte, error) {
	slog.Debug("exec", "argv", append([]string{"limactl", "shell", name, "--"}, args...))
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	fullArgs := append([]string{"shell", name, "--"}, args...)
	cmd := exec.CommandContext(ctx, "limactl", fullArgs...)
	slog.Debug("exec", "argv", cmd.Args)
	return cmd.CombinedOutput()
}

var runShellOutput = func(name string, args ...string) (stdout []byte, stderr []byte, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	fullArgs := append([]string{"shell", name, "--"}, args...)
	cmd := exec.CommandContext(ctx, "limactl", fullArgs...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	slog.Debug("exec", "argv", cmd.Args)
	runErr := cmd.Run()
	return outBuf.Bytes(), errBuf.Bytes(), runErr
}

var runShellInput = func(name string, stdin []byte, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "limactl", append([]string{"shell", name, "--"}, args...)...)
	cmd.Stdin = bytes.NewReader(stdin)
	slog.Debug("exec", "argv", cmd.Args)
	return cmd.CombinedOutput()
}

func buildLimaShellCmd(name string, args ...string) *exec.Cmd {
	fullArgs := append([]string{"shell", name, "--"}, args...)
	return exec.Command("limactl", fullArgs...)
}

var runShellStream = func(name string, args ...string) error {
	cmd := buildLimaShellCmd(name, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	slog.Debug("exec", "argv", cmd.Args)
	return cmd.Run()
}

var runCopy = func(src, dst string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "limactl", "copy", src, dst)
	slog.Debug("exec", "argv", cmd.Args)
	return cmd.CombinedOutput()
}

var runRsyncPush = func(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "rsync", args...)
	slog.Debug("exec", "argv", cmd.Args)
	return cmd.CombinedOutput()
}

var runStop = func(name string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "limactl", "stop", "--force", name)
	slog.Debug("exec", "argv", cmd.Args)
	return cmd.CombinedOutput()
}

func stopBestEffort(name string) {
	if out, err := runStop(name); err != nil {
		slog.Debug("limactl stop best-effort failed; proceeding to delete", "name", name, "err", err, "output", string(out))
	}
}

var runDestroy = func(name string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "limactl", "delete", "--force", name)
	slog.Debug("exec", "argv", cmd.Args)
	return cmd.CombinedOutput()
}
