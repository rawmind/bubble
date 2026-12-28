package vm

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

//go:embed provision/limit-network.sh
var limitNetworkScript string

const removeLimitScript = `set -eu
exec 9>/run/bubble-limit-network.lock
flock 9
systemctl stop "bubble-proxy-$1" 2>/dev/null || true
rm -f "/etc/bubble/proxy/$1.sites" "/etc/bubble/proxy/$1.conf"
nft "table inet bubble_limit_$1; delete table inet bubble_limit_$1"`

const proxyPort = "8888"

func limitedNetworkNameFor(sandboxName string) string {
	return composeProjectNameFor(sandboxName) + "_limited"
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

func removeNetworkLimit(vmName string, cfg config.Config) error {
	network := limitedNetworkNameFor(cfg.Name)
	exists, err := NetworkExists(vmName, network)
	if err != nil || !exists {
		return err
	}
	if out, err := runShellExec(vmName, "sudo", "sh", "-c", removeLimitScript, "bubble-remove-limit", limitID(network)); err != nil {
		return subprocess.WrapExitError("Failed to remove the proxy for allowed sites", out, err)
	}
	return RemoveNetwork(vmName, network)
}

func limitNetwork(vmName string, cfg config.Config) (string, string, error) {
	composeUp, err := NetworkExists(vmName, networkNameFor(cfg.Name))
	if err != nil {
		return "", "", err
	}
	if composeUp {
		return "", "", errors.New("bubble: error: this workspace has allow:, so the agent could not reach the compose stack of this project. Run `bubble compose down` first, or remove allow:")
	}

	network := limitedNetworkNameFor(cfg.Name)
	if err := EnsureNetwork(vmName, cfg, network, "--internal"); err != nil {
		return "", "", err
	}
	path, err := conflistPathFor(network)
	if err != nil {
		return "", "", err
	}
	conflist, err := readFromVM(vmName, "sudo", "cat", path)
	if err != nil {
		return "", "", subprocess.WrapExitError("Failed to read network conflist", conflist, err)
	}
	addr, err := parseBridgeAddress(conflist)
	if err != nil {
		return "", "", err
	}

	args := []string{"sudo", "sh", "-c", limitNetworkScript, "bubble-limit-network", addr.bridge, addr.gateway.String(), fmt.Sprint(addr.prefix), limitID(network)}
	if out, err := runShellExec(vmName, append(args, siteFilters(cfg.AllowedSites)...)...); err != nil {
		return "", "", subprocess.WrapExitError("Failed to limit the sandbox to its allowed sites", out, err)
	}
	return network, "http://" + addr.gateway.String() + ":" + proxyPort, nil
}

func sessionNetwork(vmName string, cfg config.Config, explicit string) (string, config.Config, error) {
	if !cfg.LimitSites {
		network, err := resolveShellNetwork(vmName, cfg, explicit)
		return network, cfg, err
	}
	if explicit != "" {
		return "", cfg, errors.New("bubble: error: this workspace has allow:, which does not work together with --network; leave out --network, or remove allow:")
	}
	network, proxy, err := limitNetwork(vmName, cfg)
	cfg.SiteProxy = proxy
	return network, cfg, err
}

func siteProxyArgs(cfg config.Config, network string) ([]string, error) {
	if !cfg.LimitSites {
		return nil, nil
	}
	if cfg.SiteProxy == "" || network != limitedNetworkNameFor(cfg.Name) {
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
