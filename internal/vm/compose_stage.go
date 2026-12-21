package vm

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"gopkg.in/yaml.v3"

	"bubble/internal/subprocess"
)

func composeOverride(doc composeDoc, netName string) ([]byte, error) {
	services := make(map[string]any, len(doc.Services))
	for name := range doc.Services {
		services[name] = map[string]any{
			"runtime":      sandboxRuntime,
			"security_opt": []string{sandboxSecurityOpt},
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
	cleanup = func() {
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

func refuseForeignVolumeRemoval(data []byte, artifact string) error {
	doc, err := parseCompose(data, artifact)
	if err != nil {
		return err
	}
	var offenders []string
	for _, key := range sortedKeys(doc.Volumes) {
		volume, _, err := decodeComposeVolume(doc.Volumes[key])
		switch {
		case err != nil:
			offenders = append(offenders, fmt.Sprintf("volume %q could not be read", key))
		case volume.Name != "":
			offenders = append(offenders, fmt.Sprintf("volume %q sets name: %s", key, volume.Name))
		case volume.External.Kind != 0 && volume.External.Value != "false":
			offenders = append(offenders, fmt.Sprintf("volume %q is external", key))
		}
	}
	if len(offenders) == 0 {
		return nil
	}
	return fmt.Errorf("bubble: error: `bubble compose down -v` could delete volumes that belong to another project in the shared VM (%s):\n  • %s\n→ run `bubble compose down` without -v to stop the stack and keep its volumes", artifact, strings.Join(offenders, "\n  • "))
}

var verifyServicesSandboxed = checkServicesSandboxed

func checkServicesSandboxed(vmName, proj string) error {
	stdout, stderr, err := runShellOutput(vmName, "sudo", "nerdctl", "ps", "-q", "--no-trunc", "--filter", "label=com.docker.compose.project="+proj)
	if err != nil {
		return subprocess.WrapExitError("Failed to list the compose stack's containers", stderr, err)
	}
	ids := strings.Fields(string(stdout))
	if len(ids) == 0 {
		return nil
	}
	stdout, stderr, err = runShellOutput(vmName, append([]string{"sudo", "nerdctl", "inspect", "--mode=native"}, ids...)...)
	if err != nil {
		return subprocess.WrapExitError("Failed to check which runtime the compose services use", stderr, err)
	}
	var containers []struct {
		ID      string
		Labels  map[string]string
		Runtime struct {
			Options struct {
				Value string `json:"value"`
			}
		}
	}
	if err := json.Unmarshal(stdout, &containers); err != nil {
		return fmt.Errorf("bubble: error: could not read which runtime the compose services use: %w", err)
	}
	if len(containers) != len(ids) {
		return errors.New("bubble: error: could not check which runtime every compose service uses — run `bubble compose down`, then `bubble compose up`")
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
