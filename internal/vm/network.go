package vm

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"

	"bubble/internal/config"
	"bubble/internal/subprocess"
)

var composeInvalidRe = regexp.MustCompile(`[^a-z0-9_-]+`)
var networkNameRe = regexp.MustCompile(`^[a-z0-9_-]+$`)

const nerdctlDefaultNetworkName = "bridge"
const nerdctlDefaultBridgeInterface = "nerdctl0"

func composeProjectNameFor(sandboxName string) string {
	stripped := composeInvalidRe.ReplaceAllString(strings.ToLower(sandboxName), "")
	trimmed := strings.TrimLeft(stripped, "-_")
	if trimmed == "" {
		return "bubble"
	}
	return trimmed
}

func networkNameFor(sandboxName string) string {
	return composeProjectNameFor(sandboxName) + "_default"
}

func ProjectNetworkName(sandboxName string) string {
	return networkNameFor(sandboxName)
}

func conflistPathFor(networkName string) (string, error) {
	if !networkNameRe.MatchString(networkName) {
		return "", fmt.Errorf("bubble: error: refusing to build conflist path for invalid network name %q", networkName)
	}
	return "/etc/cni/net.d/default/nerdctl-" + networkName + ".conflist", nil
}

func bridgeInterfaceFor(networkName string) string {
	if networkName == nerdctlDefaultNetworkName {
		return nerdctlDefaultBridgeInterface
	}
	sum := sha256.Sum256([]byte(networkName))
	return "br-" + hex.EncodeToString(sum[:])[:12]
}

func isMissingLinkError(msg string) bool {
	return strings.Contains(msg, "cannot find device") ||
		strings.Contains(msg, "no such device") ||
		strings.Contains(msg, "does not exist")
}

func patchLoopbackConflist(conflist []byte) ([]byte, bool, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(conflist, &top); err != nil {
		return nil, false, fmt.Errorf("bubble: error: could not parse CNI conflist: %w", err)
	}

	pluginsRaw, ok := top["plugins"]
	if !ok {
		return nil, false, fmt.Errorf("bubble: error: CNI conflist has no plugins array")
	}

	var plugins []json.RawMessage
	if err := json.Unmarshal(pluginsRaw, &plugins); err != nil {
		return nil, false, fmt.Errorf("bubble: error: could not parse CNI conflist plugins: %w", err)
	}

	loopbackIndex := -1
	for i, plugin := range plugins {
		var typed struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(plugin, &typed); err != nil {
			return nil, false, fmt.Errorf("bubble: error: could not parse CNI plugin entry: %w", err)
		}
		if typed.Type == "loopback" {
			loopbackIndex = i
			break
		}
	}

	if loopbackIndex > 0 || (loopbackIndex == 0 && len(plugins) == 1) {
		return conflist, false, nil
	}

	var patchedPlugins []json.RawMessage
	if loopbackIndex == 0 {
		patchedPlugins = append(patchedPlugins, plugins[1:]...)
		patchedPlugins = append(patchedPlugins, plugins[0])
	} else {
		patchedPlugins = append(patchedPlugins, plugins...)
		patchedPlugins = append(patchedPlugins, json.RawMessage(`{"type":"loopback"}`))
	}

	newPlugins, err := json.Marshal(patchedPlugins)
	if err != nil {
		return nil, false, err
	}
	top["plugins"] = newPlugins

	out, err := json.Marshal(top)
	if err != nil {
		return nil, false, err
	}
	return out, true, nil
}

func isNetworkNotFound(msg string) bool {
	return strings.Contains(msg, "no such") ||
		strings.Contains(msg, "not found") ||
		strings.Contains(msg, "no network found") ||
		strings.Contains(msg, "unable to find any network matching")
}

func EnsureNetwork(vmName string, cfg config.Config, networkName string, createFlags ...string) error {
	out, err := runShellExec(vmName, "sudo", "nerdctl", "network", "inspect", networkName)
	if err == nil {
		return ensureLoopbackPatched(vmName, networkName)
	}

	msg := strings.ToLower(string(out))
	if !isNetworkNotFound(msg) {
		return subprocess.WrapExitError("Failed to inspect network", out, err)
	}

	if err := removeOrphanedBridge(vmName, networkName); err != nil {
		return err
	}

	if createOut, createErr := runShellExec(vmName, append(append([]string{"sudo", "nerdctl", "network", "create"}, createFlags...), networkName)...); createErr != nil {
		return subprocess.WrapExitError("Failed to create network", createOut, createErr)
	}

	return ensureLoopbackPatched(vmName, networkName)
}

func removeOrphanedBridge(vmName, networkName string) error {
	if networkName == nerdctlDefaultNetworkName {
		return nil
	}

	out, err := runShellExec(vmName, "sudo", "ip", "link", "delete", bridgeInterfaceFor(networkName))
	if err == nil {
		return nil
	}
	if isMissingLinkError(strings.ToLower(string(out))) {
		return nil
	}
	return subprocess.WrapExitError("Failed to remove orphaned network bridge", out, err)
}

func NetworkExists(vmName, networkName string) (bool, error) {
	out, err := queryVM(vmName, "sudo", "nerdctl", "network", "inspect", networkName)
	if err == nil {
		return true, nil
	}
	msg := strings.ToLower(string(out))
	if isNetworkNotFound(msg) {
		return false, nil
	}
	return false, subprocess.WrapExitError("Failed to inspect network", out, err)
}

func RemoveNetwork(vmName, networkName string) error {
	rmOut, rmErr := runShellExec(vmName, "sudo", "nerdctl", "network", "rm", networkName)
	if rmErr != nil {
		msg := strings.ToLower(string(rmOut))
		if !isNetworkNotFound(msg) {
			return subprocess.WrapExitError("Failed to remove network", rmOut, rmErr)
		}
	}

	conflistPath, err := conflistPathFor(networkName)
	if err != nil {
		return err
	}
	if out, err := runShellExec(vmName, "sudo", "rm", "-f", conflistPath); err != nil {
		return subprocess.WrapExitError("Failed to remove network conflist", out, err)
	}
	return nil
}

func ensureLoopbackPatched(vmName, networkName string) error {
	conflistPath, err := conflistPathFor(networkName)
	if err != nil {
		return err
	}

	raw, err := readFromVM(vmName, "sudo", "cat", conflistPath)
	if err != nil {
		return subprocess.WrapExitError("Failed to read network conflist", raw, err)
	}

	patched, changed, err := patchLoopbackConflist(raw)
	if err != nil {
		return err
	}
	if !changed {
		return nil
	}

	tmp, err := os.CreateTemp("", "bubble-conflist-*")
	if err != nil {
		return fmt.Errorf("bubble: error: could not stage network conflist: %w", err)
	}
	defer os.Remove(tmp.Name())

	if _, err := tmp.Write(patched); err != nil {
		tmp.Close()
		return fmt.Errorf("bubble: error: could not stage network conflist: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("bubble: error: could not stage network conflist: %w", err)
	}

	staged := "/tmp/nerdctl-" + networkName + ".conflist"
	if out, err := runCopy(tmp.Name(), vmName+":"+staged); err != nil {
		return subprocess.WrapExitError("Failed to copy network conflist into VM", out, err)
	}

	if out, err := runShellExec(vmName, "sudo", "cp", staged, conflistPath); err != nil {
		return subprocess.WrapExitError("Failed to install patched network conflist", out, err)
	}

	return nil
}
