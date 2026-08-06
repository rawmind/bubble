//go:build integration

package integration

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/naming"
	"bubble/internal/vm"
)

const composeRunningStatus = "running"

func nerdctlBridgeName(networkName string) string {
	sum := sha256.Sum256([]byte(networkName))
	return "br-" + hex.EncodeToString(sum[:])[:12]
}

func vmExec(t *testing.T, vmName, script string) (string, error) {
	t.Helper()
	out, err := exec.Command("limactl", "shell", vmName, "--", "sh", "-c", script).CombinedOutput()
	return string(out), err
}

const composeManifest = `services:
  web:
    image: nginx:alpine
`

const composePortManifest = `services:
  web:
    image: nginx:alpine
    ports:
      - "8080:80"
`

const composeDeclaredNetworkManifest = `services:
  web:
    image: nginx:alpine
    networks:
      - app
networks:
  app:
`

const composeSelectiveManifest = `services:
  web:
    image: nginx:alpine
    depends_on:
      - api
  api:
    image: nginx:alpine
  db:
    image: nginx:alpine
`

func TestIntegration_ComposeLifecycle(t *testing.T) {
	requireRealVM(t)

	bin := buildBinary(t)
	proj := scratchProject(t)
	require.NoError(t, os.WriteFile(filepath.Join(proj, "compose.yaml"), []byte(composeManifest), 0o644))

	name, err := naming.NameWithPostfix(proj)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)

	t.Cleanup(func() {
		out, err := runBubble(t, bin, proj, "compose", "down")
		t.Logf("teardown: bubble compose down (%v): %s", err, strings.TrimSpace(out))
		out, err = runBubble(t, bin, proj, "destroy")
		t.Logf("teardown: bubble destroy (%v): %s", err, strings.TrimSpace(out))
		_ = os.RemoveAll(cfg.SandboxDir)
	})

	up, err := runBubbleTimeout(t, bin, proj, shellTimeout, "compose", "up")
	require.NoError(t, err,
		"cold `bubble compose up` (no prior shell) must bring the stack up detached: %s", up)

	require.FileExists(t, cfg.ComposeLogPath(),
		"bubble compose up must capture its transcript to a host-visible compose.log")

	ps, err := runBubble(t, bin, proj, "compose", "ps")
	require.NoError(t, err, "bubble compose ps must succeed host-side: %s", ps)
	require.Contains(t, ps, "web", "bubble compose ps must list the `web` service: %s", ps)

	probe := `bash -c 'exec 3<>/dev/tcp/web/80' && printf '%s\n' BUBBLE""WEBOK || printf '%s\n' BUBBLE""WEBFAIL`
	shellOut := enterShell(t, bin, proj, probe)
	require.Contains(t, shellOut, "BUBBLEWEBOK",
		"a bubble shell must auto-join the compose network and reach `web:80` by name over TCP: %s", shellOut)
	require.NotContains(t, shellOut, "BUBBLEWEBFAIL", shellOut)

	logsOut, err := runBubble(t, bin, proj, "compose", "logs", "web")
	require.NoError(t, err,
		"bubble compose logs web must stream host-side and return (non-follow): %s", logsOut)

	restartOut, err := runBubble(t, bin, proj, "compose", "restart", "web")
	require.NoError(t, err,
		"bubble compose restart web must restart the service without a down/up cycle: %s", restartOut)

	down, err := runBubble(t, bin, proj, "compose", "down")
	require.NoError(t, err,
		"bubble compose down must tear the stack + network down: %s", down)

	psAfter, _ := runBubble(t, bin, proj, "compose", "ps")
	require.NotContains(t, psAfter, composeRunningStatus,
		"after bubble compose down, no service may still be running: %s", psAfter)

	bridge := nerdctlBridgeName(vm.ProjectNetworkName(name))
	linkOut, _ := vmExec(t, name, "ip link show "+bridge+" 2>&1")
	require.Contains(t, linkOut, "does not exist",
		"bubble compose down must leave NO %s link behind: nerdctl reads the bridge interface name from "+
			"plugins[0], so the loopback CNI patch must stay APPENDED or `nerdctl network rm` silently skips "+
			"bridge teardown and the next up dies on `already has an IP address different from`: %s",
		bridge, linkOut)

	reup, reupErr := runBubbleTimeout(t, bin, proj, shellTimeout, "compose", "up")
	require.NoError(t, reupErr,
		"a down→up cycle must succeed: compose down removes the network, and with the loopback plugin "+
			"appended (bridge stays at plugins[0]) nerdctl tears the br-<id> link down with it, so the "+
			"next up re-creates the network cleanly: %s", reup)
	require.NotContains(t, reup, "already has an IP address different from",
		"the stale-bridge CNI failure must not reappear: %s", reup)
}

func TestIntegration_ComposeSelectiveLaunch(t *testing.T) {
	requireRealVM(t)

	bin := buildBinary(t)
	proj := scratchProject(t)
	require.NoError(t, os.WriteFile(filepath.Join(proj, "compose.yaml"), []byte(composeSelectiveManifest), 0o644))

	name, err := naming.NameWithPostfix(proj)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)

	t.Cleanup(func() {
		out, err := runBubble(t, bin, proj, "compose", "down")
		t.Logf("teardown: bubble compose down (%v): %s", err, strings.TrimSpace(out))
		out, err = runBubble(t, bin, proj, "destroy")
		t.Logf("teardown: bubble destroy (%v): %s", err, strings.TrimSpace(out))
		_ = os.RemoveAll(cfg.SandboxDir)
	})

	up, err := runBubbleTimeout(t, bin, proj, shellTimeout, "compose", "up", "web")
	require.NoError(t, err,
		"`bubble compose up web` must start only the web service plus its depends_on closure: %s", up)

	ps, err := runBubble(t, bin, proj, "compose", "ps")
	require.NoError(t, err, "bubble compose ps must succeed host-side: %s", ps)
	require.Contains(t, ps, "web",
		"selective launch must start the named `web` service: %s", ps)
	require.Contains(t, ps, "api",
		"selective launch must start web's depends_on `api` (nerdctl default closure, D-03): %s", ps)
	require.NotContains(t, ps, "db",
		"selective launch must NOT start the unrelated standalone `db` service (proves nerdctl honors [SERVICE...], A1/A2): %s", ps)
}

func TestIntegration_SharedComposeCoexist(t *testing.T) {
	requireRealVM(t)

	bin := buildBinary(t)

	projA := scratchProject(t)
	require.NoError(t, os.WriteFile(filepath.Join(projA, "compose.yaml"), []byte(composePortManifest), 0o644))
	nameA, err := naming.NameWithPostfix(projA)
	require.NoError(t, err)
	cfgA, err := config.New(nameA)
	require.NoError(t, err)

	projB := scratchProject(t)
	require.NoError(t, os.WriteFile(filepath.Join(projB, "compose.yaml"), []byte(composeManifest), 0o644))
	nameB, err := naming.NameWithPostfix(projB)
	require.NoError(t, err)
	cfgB, err := config.New(nameB)
	require.NoError(t, err)

	projC := scratchProject(t)
	require.NoError(t, os.WriteFile(filepath.Join(projC, "compose.yaml"), []byte(composePortManifest), 0o644))
	nameC, err := naming.NameWithPostfix(projC)
	require.NoError(t, err)
	cfgC, err := config.New(nameC)
	require.NoError(t, err)

	netA := vm.ProjectNetworkName(nameA)
	netB := vm.ProjectNetworkName(nameB)
	require.NotEqual(t, netA, netB,
		"two distinct projects must derive distinct <proj>_default networks so their stacks never collide in the one shared VM")
	projAStack := strings.TrimSuffix(netA, "_default")

	t.Cleanup(func() {
		out, err := runBubble(t, bin, projA, "compose", "down")
		t.Logf("teardown: project A compose down (%v): %s", err, strings.TrimSpace(out))
		out, err = runBubble(t, bin, projB, "compose", "down")
		t.Logf("teardown: project B compose down (%v): %s", err, strings.TrimSpace(out))
		out, err = runBubble(t, bin, projC, "compose", "down")
		t.Logf("teardown: project C compose down (%v): %s", err, strings.TrimSpace(out))
		destroySharedBestEffort(t, bin, projA)
		_ = os.RemoveAll(cfgA.SandboxDir)
		_ = os.RemoveAll(cfgB.SandboxDir)
		_ = os.RemoveAll(cfgC.SandboxDir)
	})

	bindA := enterSharedShell(t, bin, projA, "true")
	t.Logf("project A shared bind transcript: %s", strings.TrimSpace(bindA))
	bindB := enterSharedShell(t, bin, projB, "true")
	t.Logf("project B shared bind transcript: %s", strings.TrimSpace(bindB))

	upA, err := runBubbleTimeout(t, bin, projA, shellTimeout, "compose", "up")
	require.NoError(t, err, "project A `compose up` must succeed in the shared VM: %s", upA)
	upB, err := runBubbleTimeout(t, bin, projB, shellTimeout, "compose", "up")
	require.NoError(t, err, "project B `compose up` must coexist in the shared VM: %s", upB)

	psA, err := runBubble(t, bin, projA, "compose", "ps")
	require.NoError(t, err, "project A compose ps must succeed host-side: %s", psA)
	require.Contains(t, psA, composeRunningStatus,
		"project A stack must report %s in the shared VM: %s", composeRunningStatus, psA)

	psB, err := runBubble(t, bin, projB, "compose", "ps")
	require.NoError(t, err, "project B compose ps must succeed host-side: %s", psB)
	require.Contains(t, psB, composeRunningStatus,
		"project B stack must coexist %s in the shared VM: %s", composeRunningStatus, psB)

	bindC := enterSharedShell(t, bin, projC, "true")
	t.Logf("project C shared bind transcript: %s", strings.TrimSpace(bindC))
	clash, clashErr := runBubbleTimeout(t, bin, projC, shellTimeout, "compose", "up")
	require.Error(t, clashErr,
		"D-04: project C publishing host port 8080 (already held by project A) must be refused before nerdctl compose up: %s", clash)
	require.Contains(t, clash, "8080",
		"D-04: the collision refusal must name the conflicting host port: %s", clash)
	require.Contains(t, clash, projAStack,
		"D-04: the collision refusal must name the sibling stack (project A's compose project) holding the port: %s", clash)

	nerdctlPs := enterSharedShell(t, bin, projA, "sudo nerdctl ps --format '{{json .}}' || true")
	t.Logf("shared-VM `nerdctl ps --format '{{json .}}'` field shape (pins D-04 A1/A2 for plan 14-02):\n%s", nerdctlPs)

	networks := enterSharedShell(t, bin, projA, "sudo nerdctl network ls || true")
	t.Logf("shared-VM `nerdctl network ls` (expect distinct %s and %s):\n%s", netA, netB, networks)

	downA, err := runBubble(t, bin, projA, "compose", "down")
	require.NoError(t, err, "project A compose down must tear only project A's stack down: %s", downA)

	psBAfter, err := runBubble(t, bin, projB, "compose", "ps")
	require.NoError(t, err, "project B compose ps must still succeed after project A down: %s", psBAfter)
	require.Contains(t, psBAfter, composeRunningStatus,
		"D-06: a compose down on project A must leave project B's coexisting stack running: %s", psBAfter)

	psAAfter, _ := runBubble(t, bin, projA, "compose", "ps")
	require.NotContains(t, psAAfter, composeRunningStatus,
		"after project A down, project A must have no running service: %s", psAAfter)
}

func TestIntegration_ComposeMissingFileFailsHostSide(t *testing.T) {
	requireRealVM(t)

	bin := buildBinary(t)
	proj := scratchProject(t)

	out, err := runBubble(t, bin, proj, "compose", "up")
	require.Error(t, err,
		"bubble compose up with no compose file must fail: %s", out)
	require.NotContains(t, strings.ToLower(out), "limactl",
		"a missing compose file must fail host-side before any VM work — no limactl invocation: %s", out)
}

func TestIntegration_ComposeDeclaredNetworkJoinsSessionNetwork(t *testing.T) {
	requireRealVM(t)

	bin := buildBinary(t)
	proj := scratchProject(t)
	require.NoError(t, os.WriteFile(filepath.Join(proj, "compose.yaml"), []byte(composeDeclaredNetworkManifest), 0o644))

	name, err := naming.NameWithPostfix(proj)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)

	sessionNet := vm.ProjectNetworkName(name)
	declaredNet := strings.TrimSuffix(sessionNet, "_default") + "_app"

	t.Cleanup(func() {
		out, err := runBubble(t, bin, proj, "compose", "down")
		t.Logf("teardown: bubble compose down (%v): %s", err, strings.TrimSpace(out))
		out, err = runBubble(t, bin, proj, "destroy")
		t.Logf("teardown: bubble destroy (%v): %s", err, strings.TrimSpace(out))
		_ = os.RemoveAll(cfg.SandboxDir)
	})

	up, err := runBubbleTimeout(t, bin, proj, shellTimeout, "compose", "up")
	require.NoError(t, err,
		"`bubble compose up` for a compose file that declares a custom top-level network (`app`) must succeed: %s", up)

	networks := enterShell(t, bin, proj, "sudo nerdctl network ls || true")
	require.Contains(t, networks, sessionNet,
		"the compose network override must attach services to the bubble-managed, loopback-patched %s network: %s", sessionNet, networks)
	require.NotContains(t, networks, declaredNet,
		"the declared `app` network must be remapped to %s — nerdctl must NOT create a separate %s network (the shared-compose-net-mismatch bug): %s", sessionNet, declaredNet, networks)

	okSnippet, okWant := okSignal("DECLAREDNETOK")
	failSnippet, failWant := okSignal("DECLAREDNETFAIL")
	probe := `bash -c 'exec 3<>/dev/tcp/web/80' && ` + okSnippet + ` || ` + failSnippet
	shellOut := enterShell(t, bin, proj, probe)
	require.Contains(t, shellOut, okWant,
		"with the network override a bubble shell (joined to %s) must reach the compose `web` service by name over TCP — the sandbox↔compose connectivity the fix restores: %s", sessionNet, shellOut)
	require.NotContains(t, shellOut, failWant, shellOut)
}
