//go:build integration

package integration

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/naming"
)

const listenOnPrivateAddress = `set -eu
sudo systemctl stop bubble-it-private 2>/dev/null || true
grep -q private.bubble.test /etc/hosts || echo 127.0.0.1 private.bubble.test | sudo tee -a /etc/hosts >/dev/null
sudo systemd-run --quiet --collect --unit bubble-it-private python3 -m http.server 80 --bind 127.0.0.1 --directory /usr/share/doc
for _ in $(seq 50); do
  curl -fsS -m 5 -o /dev/null http://private.bubble.test/ 2>/dev/null && exit 0
  sleep 0.2
done
exit 1`

const reachWithoutProxy = `
! curl -sS -m 5 -o /dev/null --noproxy '*' --resolve github.com:443:140.82.121.4 https://github.com/ || { echo DIRECT-HTTPS; exit 1; }
! curl -sS -m 5 -o /dev/null --noproxy '*' https://1.1.1.1/ || { echo DIRECT-IP; exit 1; }
! timeout 10 getent hosts github.com || { echo DNS; exit 1; }
curl -s -m 70 -D - -o /dev/null http://private.bubble.test/ | grep -qi "^X-Squid-Error: ERR_CONNECT_FAIL" || { echo PRIVATE-ADDRESS; exit 1; }
vm=${HTTPS_PROXY#http://}
curl -sS -m 5 -o /dev/null --noproxy "*" "http://${vm%:*}:22/"
[ $? = 28 ] || { echo VM-SERVICE; exit 1; }
curl -sS -m 30 -o /dev/null https://github.com/ || { echo PROXY; exit 1; }
echo "$HTTPS_PROXY"`

func writeAllowWorkspace(t *testing.T, project, allow string) string {
	t.Helper()
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	dir := filepath.Join(home, ".config", "bubble", "workspaces")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	name := fmt.Sprintf("bubble-it-%d", os.Getpid())
	file, err := os.OpenFile(filepath.Join(dir, name+".yaml"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Remove(file.Name()) })
	_, err = fmt.Fprintf(file, "main: %q\nallow: [%s]\n", project, allow)
	require.NoError(t, err)
	require.NoError(t, file.Close())
	return name
}

func TestIntegration_NetworkLogShowsAllowedAndBlockedSites(t *testing.T) {
	requireRealVM(t)
	bin := buildBinary(t)
	project := reusedProject(t)
	name := writeAllowWorkspace(t, project, "github.com")

	stdout, stderr, code := runBubbleRun(t, bin, project, "", "--ws", name, "--", "sh", "-c",
		"curl -sS -m 30 -o /dev/null https://github.com/ || exit 1; ! curl -sS -m 30 -o /dev/null https://example.com/")
	require.Zero(t, code, "stdout:\n%s\nstderr:\n%s", stdout, stderr)

	out, err := runBubble(t, bin, project, "network", "log", "--ws", name)
	require.NoError(t, err, out)
	require.Regexp(t, `allowed .*github\.com:443`, out)
	require.Regexp(t, `blocked .*example\.com:443`, out)
}

func TestIntegration_AllowLeavesNoWayAroundTheProxy(t *testing.T) {
	requireRealVM(t)
	bin := buildBinary(t)
	project := reusedProject(t)
	name := writeAllowWorkspace(t, project, "github.com, private.bubble.test")

	stdout, stderr, code := runBubbleRun(t, bin, project, "", "--", "true")
	require.Zero(t, code, "stdout:\n%s\nstderr:\n%s", stdout, stderr)
	vmName, err := naming.NameWithPostfix(project)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = exec.Command("limactl", "shell", "--workdir", "/", vmName, "--", "sudo", "sh", "-c",
			"systemctl stop bubble-it-private; sed -i /private.bubble.test/d /etc/hosts").Run()
	})
	out, err := exec.Command("limactl", "shell", "--workdir", "/", vmName, "--", "sh", "-c", listenOnPrivateAddress).CombinedOutput()
	require.NoError(t, err, "the VM must reach the private address, otherwise the check below proves nothing: %s", out)

	stdout, stderr, code = runBubbleRun(t, bin, project, "", "--ws", name, "--", "sh", "-c", reachWithoutProxy)
	require.Zero(t, code, "stdout:\n%s\nstderr:\n%s", stdout, stderr)
	proxy := regexp.MustCompile(`http://[0-9.]+:8888`).FindString(stdout)
	require.NotEmpty(t, proxy, stdout)

	stdout, stderr, code = runBubbleRun(t, bin, project, "", "--", "sh", "-c",
		`curl -sS -m 5 -o /dev/null "$1"; [ $? = 28 ] && curl -sS -m 30 -o /dev/null https://github.com/`, "sh", proxy)
	require.Zero(t, code, "a sandbox outside the limited network reached its proxy, or had no network at all\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
	out, err = exec.Command("limactl", "shell", "--workdir", "/", vmName, "--", "sudo", "ss", "-Hltn", "src", strings.TrimPrefix(proxy, "http://")).CombinedOutput()
	require.NoError(t, err, "%s", out)
	require.Contains(t, string(out), "LISTEN", "without a running proxy, the check above proves nothing")
}

func TestIntegration_NetworkLogShowsConnectionsOfAnOpenSandbox(t *testing.T) {
	requireRealVM(t)
	bin := buildBinary(t)
	project := reusedProject(t)

	stdout, stderr, code := runBubbleRun(t, bin, project, "", "--", "sh", "-c",
		`curl -sS -m 30 -o /dev/null https://github.com/ && curl -sS -m 30 -o /dev/null http://example.com/ || exit 1
curl -s -m 5 -o /dev/null http://1.1.1.1:53/
curl -s -m 5 -o /dev/null --http0.9 "http://$(hostname -i | cut -d" " -f1 | sed "s/[.][0-9]*$/.1/"):22/"
sleep 4`)
	require.Zero(t, code, "stdout:\n%s\nstderr:\n%s", stdout, stderr)
	require.NotContains(t, stderr, "not logged")

	out, err := runBubble(t, bin, project, "network", "log")
	require.NoError(t, err, out)
	require.Regexp(t, `open +\d.*B +\d.*B +github\.com:443 \(\d+\.\d+\.\d+\.\d+\)`, out)
	require.Regexp(t, `open +\d.*B +\d.*B +example\.com:80 \(\d+\.\d+\.\d+\.\d+\)`, out)
	require.Regexp(t, `1\.1\.1\.1:53\n`, out, "only lookups at the DNS server of the VM may be left out")
	require.Regexp(t, `open .* \d+\.\d+\.\d+\.1:22\n`, out, "connections to the VM itself must be logged")

	out, err = runBubble(t, bin, project, "reset", "--force")
	require.NoError(t, err, out)
	vmName, err := naming.NameWithPostfix(project)
	require.NoError(t, err)
	left, err := exec.Command("limactl", "shell", "--workdir", "/", vmName, "--", "sudo", "sh", "-c",
		"systemctl list-units --no-legend --plain 'bubble-watch-*'; nft list tables | grep bubble_watch; ls /etc/bubble/watch; true").CombinedOutput()
	require.NoError(t, err, "%s", left)
	require.Empty(t, strings.TrimSpace(string(left)))
	out, err = runBubble(t, bin, project, "network", "log")
	require.NoError(t, err, out)
	require.Contains(t, out, "github.com:443", "reset must keep the log")
}
