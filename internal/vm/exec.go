package vm

import (
	"bytes"
	"os/exec"
)

// runCreate is an overridable package-level var (matching
// internal/preflight's lookPath/runVersion pattern) driving
// `limactl create -y --name=<name> -` with the Lima YAML document piped
// over stdin (Pattern 2).
var runCreate = func(name string, yamlDoc []byte) ([]byte, error) {
	cmd := exec.Command("limactl", "create", "-y", "--name="+name, "-")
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
// `limactl shell <name> -- <args...>`.
var runShellExec = func(name string, args ...string) ([]byte, error) {
	fullArgs := append([]string{"shell", name, "--"}, args...)
	return exec.Command("limactl", fullArgs...).CombinedOutput()
}

// runCopy is an overridable package-level var driving `limactl copy <src> <dst>`.
var runCopy = func(src, dst string) ([]byte, error) {
	return exec.Command("limactl", "copy", src, dst).CombinedOutput()
}
