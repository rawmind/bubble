package vm

import (
	"io"
	"os"
	"os/exec"

	"bubble/internal/subprocess"
)

var runContainerShell = func(name string, stdin io.Reader, stdout, stderr io.Writer) error {
	args := []string{
		"shell", name, "--",
		"sudo", "nerdctl", "run", "--rm", "-it",
		"--runtime", "runsc",
		"bubble-agent",
		"bash", "-l",
	}

	cmd := exec.Command("limactl", args...)
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	return cmd.Run()
}

// EnterShell starts an interactive login shell inside a fresh, ephemeral
// bubble-agent container in the named VM.
func EnterShell(name string) error {
	if err := runContainerShell(name, os.Stdin, os.Stdout, os.Stderr); err != nil {
		return subprocess.WrapExitError("Failed to enter container shell", err)
	}
	return nil
}
