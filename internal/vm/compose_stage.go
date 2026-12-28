package vm

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"

	"gopkg.in/yaml.v3"

	"bubble/internal/subprocess"
)

func composeOverride(doc composeDoc, netName string) ([]byte, error) {
	services := make(map[string]any, len(doc.Services))
	for name := range doc.Services {
		services[name] = map[string]any{
			"runtime":       sandboxRuntime,
			"security_opt":  []string{sandboxSecurityOpt},
			"cgroup_parent": memorySlice,
		}
	}
	override := map[string]any{"services": services}
	if len(doc.Networks) > 0 {
		networks := make(map[string]any, len(doc.Networks))
		for key := range doc.Networks {
			networks[key] = map[string]any{"name": netName, "external": true}
		}
		override["networks"] = networks
	}
	data, err := yaml.Marshal(override)
	if err != nil {
		return nil, fmt.Errorf("bubble: error: could not build the compose override: %w", err)
	}
	return data, nil
}

var stageComposeFiles = writeStagedComposeFiles

func writeStagedComposeFiles(vmName, proj string, compose, override []byte) (composePath, overridePath string, cleanup func(), err error) {
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", "", nil, fmt.Errorf("bubble: error: could not name the staged compose files: %w", err)
	}
	dir := "/run/bubble/compose-" + proj + "-" + hex.EncodeToString(random[:])
	composePath, overridePath = dir+"/compose.yaml", dir+"/override.yaml"
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	cleanup = func() {
		defer signal.Stop(interrupts)
		if out, err := runShellExec(vmName, "sudo", "rm", "-rf", dir); err != nil {
			slog.Debug("could not remove staged compose files", "dir", dir, "err", err, "output", string(out))
		}
	}
	for path, data := range map[string][]byte{composePath: compose, overridePath: override} {
		script := "umask 077 && mkdir -p " + shellSingleQuote(dir) + " && cat > " + shellSingleQuote(path)
		if out, err := runShellInput(vmName, data, "sudo", "sh", "-c", script); err != nil {
			cleanup()
			return "", "", nil, subprocess.WrapExitError("Failed to stage the compose file inside the sandbox VM", out, err)
		}
	}
	return composePath, overridePath, cleanup, nil
}

func stagedComposeDir(composePath string) string {
	return strings.TrimSuffix(composePath, "/compose.yaml")
}

var refuseEscapingPaths = checkWorkspacePaths

func checkWorkspacePaths(vmName, vmWorkspace, artifact string, paths []string) error {
	args := []string{"sudo", "realpath", "-m", "-z", "--", vmWorkspace}
	for _, path := range paths {
		args = append(args, vmWorkspace+"/"+path)
	}
	stdout, stderr, err := runShellOutput(vmName, args...)
	if err != nil {
		return subprocess.WrapExitError("Failed to resolve the compose file's paths inside the sandbox", stderr, err)
	}
	resolved := strings.Split(strings.TrimSuffix(string(stdout), "\x00"), "\x00")
	if len(resolved) != len(paths)+1 || !strings.HasPrefix(resolved[0], "/") {
		return errors.New("bubble: error: could not read the compose file's resolved paths from the sandbox")
	}
	var offenders []string
	for i, path := range paths {
		if !withinDir(resolved[0], resolved[i+1]) {
			offenders = append(offenders, path+" → leads outside the workspace inside the sandbox, through a symlink")
		}
	}
	if len(offenders) > 0 {
		return composeRefusal(artifact, offenders)
	}
	return nil
}

var verifyServicesSandboxed = checkServicesSandboxed

func checkServicesSandboxed(vmName, proj string) error {
	containers, err := composeContainers(vmName, proj, false)
	if err != nil {
		return err
	}
	var unsandboxed []string
	for _, c := range containers {
		options, err := base64.StdEncoding.DecodeString(c.Runtime.Options.Value)
		if err != nil || !strings.Contains(string(options), sandboxRuntime) {
			name := c.Labels["com.docker.compose.service"]
			if name == "" {
				name = c.ID
			}
			unsandboxed = append(unsandboxed, name)
		}
	}
	if len(unsandboxed) > 0 {
		return fmt.Errorf("bubble: error: these compose services are running outside gVisor: %s — they may have been started by an older bubble; run `bubble compose down`, then `bubble compose up`", strings.Join(unsandboxed, ", "))
	}
	return nil
}
