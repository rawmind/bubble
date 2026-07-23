package vm

import (
	"bytes"
	"context"
	"log/slog"
	"os/exec"
	"time"
)

const defaultSubprocessTimeout = 8 * time.Minute

var runCreate = func(name string, yamlDoc []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "limactl", "create", "-y", "--name="+name, "-")
	cmd.Stdin = bytes.NewReader(yamlDoc)
	slog.Debug("exec", "argv", cmd.Args)
	return cmd.CombinedOutput()
}

var runStart = func(name string, timeout string) ([]byte, error) {
	cmd := exec.Command("limactl", "start", "--timeout", timeout, name)
	slog.Debug("exec", "argv", cmd.Args)
	return cmd.CombinedOutput()
}

var runShellExec = func(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	fullArgs := append([]string{"shell", name, "--"}, args...)
	cmd := exec.CommandContext(ctx, "limactl", fullArgs...)
	slog.Debug("exec", "argv", cmd.Args)
	return cmd.CombinedOutput()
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

var runDestroy = func(name string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "limactl", "delete", "--force", name)
	slog.Debug("exec", "argv", cmd.Args)
	return cmd.CombinedOutput()
}
