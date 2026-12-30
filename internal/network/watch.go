package network

import (
	"crypto/rand"
	_ "embed"
	"net"

	"bubble/internal/config"
	"bubble/internal/subprocess"
)

//go:embed watch.sh
var watchScript string

//go:embed watch.py
var watchProgram string

const removeWatchScript = `set -eu
exec 9>/run/bubble-watch-network.lock
flock -w 30 9
systemctl stop "bubble-watch-$1" 2>/dev/null || true
systemctl reset-failed "bubble-watch-$1" 2>/dev/null || true
rm -f "/etc/bubble/watch/$1.py"
nft "table inet bubble_watch_$1; delete table inet bubble_watch_$1"`

func watchID(sandboxName string) string {
	return limitID(ComposeProject(sandboxName))
}

func Watch(vm VM, cfg config.Config) (string, error) {
	mac := make(net.HardwareAddr, 6)
	if _, err := rand.Read(mac); err != nil {
		return "", err
	}
	mac[0] = 0x02
	out, err := vm.Run("sudo", "sh", "-c", watchScript, "bubble-watch-network", watchID(cfg.Name), mac.String(), watchProgram)
	if err != nil {
		return "", subprocess.WrapExitError("Failed to start the network log", out, err)
	}
	return mac.String(), nil
}

func RemoveWatch(vm VM, cfg config.Config) error {
	if out, err := vm.Run("sudo", "sh", "-c", removeWatchScript, "bubble-remove-watch", watchID(cfg.Name)); err != nil {
		return subprocess.WrapExitError("Failed to remove the network log's rules", out, err)
	}
	return nil
}
