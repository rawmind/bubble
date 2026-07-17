package vm

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"bubble/internal/config"
	"bubble/internal/subprocess"
)

//go:embed dockerfile/Dockerfile
var bubbleAgentDockerfile []byte

// buildImage builds the bubble-agent container image inside the named
// Lima VM from the embedded, unmodified copy of ai-sandbox/Dockerfile
// (D-08), writing a host-side marker file strictly after the build
// succeeds (VM-04). Every subprocess failure is wrapped via
// subprocess.WrapExitError and leaves no marker file behind.
func buildImage(name string, cfg config.Config) error {
	tmp, err := os.CreateTemp("", "bubble-agent-dockerfile-*")
	if err != nil {
		return fmt.Errorf("bubble: error: could not stage Dockerfile: %w", err)
	}
	defer os.Remove(tmp.Name())

	if _, err := tmp.Write(bubbleAgentDockerfile); err != nil {
		tmp.Close()
		return fmt.Errorf("bubble: error: could not stage Dockerfile: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("bubble: error: could not stage Dockerfile: %w", err)
	}

	if _, err := runShellExec(name, "sh", "-lc", "sudo mkdir -p /tmp/bubble-agent && sudo chown $(id -u):$(id -g) /tmp/bubble-agent"); err != nil {
		return subprocess.WrapExitError("Failed to prepare build context in VM", err)
	}

	fmt.Printf("bubble: info: copying Dockerfile into VM %q\n", name)
	if _, err := runCopy(tmp.Name(), name+":/tmp/bubble-agent/Dockerfile"); err != nil {
		return subprocess.WrapExitError("Failed to copy Dockerfile into VM", err)
	}

	if _, err := runShellExec(name, "sudo", "nerdctl", "build", "-t", "bubble-agent", "/tmp/bubble-agent"); err != nil {
		return subprocess.WrapExitError("Failed to build bubble-agent image", err)
	}

	if err := os.MkdirAll(filepath.Dir(cfg.ImageBuiltMarkerPath()), 0o755); err != nil {
		return fmt.Errorf("bubble: error: could not write image-built marker: %w", err)
	}
	if err := os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o644); err != nil {
		return fmt.Errorf("bubble: error: could not write image-built marker: %w", err)
	}

	return nil
}
