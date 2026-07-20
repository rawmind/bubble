package vm

import (
	"bytes"
	"context"
	"os/exec"
	"time"
)

const defaultSubprocessTimeout = 8 * time.Minute

var runCreate = func(name string, yamlDoc []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "limactl", "create", "-y", "--name="+name, "-")
	cmd.Stdin = bytes.NewReader(yamlDoc)
	return cmd.CombinedOutput()
}

var runStart = func(name string, timeout string) ([]byte, error) {
	return exec.Command("limactl", "start", "--timeout", timeout, name).CombinedOutput()
}

var runShellExec = func(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	fullArgs := append([]string{"shell", name, "--"}, args...)
	return exec.CommandContext(ctx, "limactl", fullArgs...).CombinedOutput()
}

var runCopy = func(src, dst string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	return exec.CommandContext(ctx, "limactl", "copy", src, dst).CombinedOutput()
}

var runDestroy = func(name string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	return exec.CommandContext(ctx, "limactl", "delete", "--force", name).CombinedOutput()
}
