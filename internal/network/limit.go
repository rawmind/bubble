package network

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"

	"bubble/internal/config"
	"bubble/internal/subprocess"
)

//go:embed limit.sh
var limitScript string

const removeLimitScript = `set -eu
exec 9>/run/bubble-limit-network.lock
flock 9
systemctl stop "bubble-proxy-$1" 2>/dev/null || true
rm -f "/etc/bubble/proxy/$1.sites" "/etc/bubble/proxy/$1.conf"
nft "table inet bubble_limit_$1; delete table inet bubble_limit_$1"`

const proxyPort = "8888"

func limitedNetwork(sandboxName string) string {
	return ComposeProject(sandboxName) + "_limited"
}

func siteFilters(sites []string) []string {
	filters := make([]string, 0, len(sites))
	for _, site := range sites {
		if parent, ok := strings.CutPrefix(site, "*."); ok {
			filters = append(filters, `^([a-z0-9_-]+\.)+`+regexp.QuoteMeta(parent)+"$")
			continue
		}
		filters = append(filters, "^"+regexp.QuoteMeta(site)+"$")
	}
	return filters
}

type bridgeAddress struct {
	bridge  string
	gateway netip.Addr
	prefix  int
}

func parseBridgeAddress(conflist []byte) (bridgeAddress, error) {
	var parsed struct {
		Plugins []struct {
			Type   string `json:"type"`
			Bridge string `json:"bridge"`
			IPAM   struct {
				Ranges [][]struct {
					Gateway netip.Addr   `json:"gateway"`
					Subnet  netip.Prefix `json:"subnet"`
				} `json:"ranges"`
			} `json:"ipam"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(conflist, &parsed); err != nil {
		return bridgeAddress{}, fmt.Errorf("bubble: error: could not parse CNI conflist: %w", err)
	}
	for _, p := range parsed.Plugins {
		if p.Type != "bridge" || p.Bridge == "" {
			continue
		}
		if len(p.IPAM.Ranges) != 1 || len(p.IPAM.Ranges[0]) != 1 || !p.IPAM.Ranges[0][0].Gateway.Is4() || !p.IPAM.Ranges[0][0].Subnet.IsValid() {
			break
		}
		r := p.IPAM.Ranges[0][0]
		return bridgeAddress{bridge: p.Bridge, gateway: r.Gateway, prefix: r.Subnet.Bits()}, nil
	}
	return bridgeAddress{}, errors.New("bubble: error: the network for allowed sites has no single IPv4 bridge")
}

func limitID(network string) string {
	sum := sha256.Sum256([]byte(network))
	return hex.EncodeToString(sum[:])[:12]
}

func RemoveLimit(vm VM, cfg config.Config) error {
	network := limitedNetwork(cfg.Name)
	exists, err := Exists(vm, network)
	if err != nil || !exists {
		return err
	}
	if out, err := vm.Run("sudo", "sh", "-c", removeLimitScript, "bubble-remove-limit", limitID(network)); err != nil {
		return subprocess.WrapExitError("Failed to remove the proxy for allowed sites", out, err)
	}
	return Remove(vm, network)
}

func Limit(vm VM, cfg config.Config) (string, string, error) {
	composeUp, err := Exists(vm, ComposeNetwork(cfg.Name))
	if err != nil {
		return "", "", err
	}
	if composeUp {
		return "", "", errors.New("bubble: error: this workspace has allow:, so the agent could not reach the compose stack of this project. Run `bubble compose down` first, or remove allow:")
	}

	network := limitedNetwork(cfg.Name)
	if err := Ensure(vm, network, "--internal"); err != nil {
		return "", "", err
	}
	path, err := conflistPathFor(network)
	if err != nil {
		return "", "", err
	}
	conflist, err := vm.Read("sudo", "cat", path)
	if err != nil {
		return "", "", subprocess.WrapExitError("Failed to read network conflist", conflist, err)
	}
	addr, err := parseBridgeAddress(conflist)
	if err != nil {
		return "", "", err
	}

	args := []string{"sudo", "sh", "-c", limitScript, "bubble-limit-network", addr.bridge, addr.gateway.String(), fmt.Sprint(addr.prefix), limitID(network)}
	if out, err := vm.Run(append(args, siteFilters(cfg.AllowedSites)...)...); err != nil {
		return "", "", subprocess.WrapExitError("Failed to limit the sandbox to its allowed sites", out, err)
	}
	return network, "http://" + addr.gateway.String() + ":" + proxyPort, nil
}

func ProxyArgs(cfg config.Config, network string) ([]string, error) {
	if !cfg.LimitSites {
		return nil, nil
	}
	if cfg.SiteProxy == "" || network != limitedNetwork(cfg.Name) {
		return nil, errors.New("bubble: error: refusing to start a sandbox whose allowed sites are not enforced")
	}
	var args []string
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
		args = append(args, "-e", name+"="+cfg.SiteProxy)
	}
	for _, name := range []string{"NO_PROXY", "no_proxy"} {
		args = append(args, "-e", name+"=localhost,127.0.0.1,::1")
	}
	return append(args, "-e", "NODE_USE_ENV_PROXY=1"), nil
}
