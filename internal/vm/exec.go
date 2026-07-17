package vm

import (
	"bytes"
	"context"
	"os/exec"
	"time"
)

// defaultSubprocessTimeout bounds runCreate, runShellExec, and runCopy
// (WR-02) at the same order of magnitude as createStartTimeout, so a
// stalled base-image download (runCreate), a hung guest session or
// `nerdctl build` (runShellExec), or a stuck file transfer (runCopy)
// surfaces as a bounded, reported error rather than blocking the bubble
// process indefinitely — consistent with the bounded treatment already
// given to runStart via limactl's own `--timeout` flag.
const defaultSubprocessTimeout = 8 * time.Minute

// runCreate is an overridable package-level var (matching
// internal/preflight's lookPath/runVersion pattern) driving
// `limactl create -y --name=<name> -` with the Lima YAML document piped
// over stdin (Pattern 2), bounded by defaultSubprocessTimeout.
var runCreate = func(name string, yamlDoc []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "limactl", "create", "-y", "--name="+name, "-")
	cmd.Stdin = bytes.NewReader(yamlDoc)
	return cmd.CombinedOutput()
}

// runStart is an overridable package-level var driving
// `limactl start --timeout <timeout> <name>`, bounding a stalled VM boot
// (Pattern 3) instead of blocking indefinitely.
var runStart = func(name string, timeout string) ([]byte, error) {
	return exec.Command("limactl", "start", "--timeout", timeout, name).CombinedOutput()
}

// runShellExec is an overridable package-level var driving
// `limactl shell <name> -- <args...>`, bounded by defaultSubprocessTimeout.
var runShellExec = func(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	fullArgs := append([]string{"shell", name, "--"}, args...)
	return exec.CommandContext(ctx, "limactl", fullArgs...).CombinedOutput()
}

// runCopy is an overridable package-level var driving `limactl copy <src>
// <dst>`, bounded by defaultSubprocessTimeout.
var runCopy = func(src, dst string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	return exec.CommandContext(ctx, "limactl", "copy", src, dst).CombinedOutput()
}
