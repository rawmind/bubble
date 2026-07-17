package vm

import (
	"io"
	"os"
	"os/exec"
	"strings"

	"bubble/internal/config"
	"bubble/internal/subprocess"
)

var newShellConfig = config.New
var runBuildImage = buildImage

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

func ensureShellImage(name string) error {
	out, err := runShellExec(name, "sudo", "nerdctl", "image", "inspect", "bubble-agent")
	if err == nil {
		return nil
	}

	msg := strings.ToLower(string(out))
	if !strings.Contains(msg, "no such object") && !strings.Contains(msg, "no such image") && !strings.Contains(msg, "not found") {
		return subprocess.WrapExitError("Failed to check bubble-agent image", err)
	}

	cfg, cfgErr := newShellConfig(name)
	if cfgErr != nil {
		return cfgErr
	}

	if buildErr := runBuildImage(name, cfg); buildErr != nil {
		return buildErr
	}

	return nil
}

func EnterShell(name string) error {
	if err := ensureShellImage(name); err != nil {
		return err
	}

	if err := runContainerShell(name, os.Stdin, os.Stdout, os.Stderr); err != nil {
		return subprocess.WrapExitError("Failed to enter container shell", err)
	}
	return nil
}
