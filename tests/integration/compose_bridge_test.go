//go:build integration

package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"bubble/internal/config"
	"bubble/internal/naming"
	"bubble/internal/network"
)

const networklessComposeFixture = "docker-compose-wo-network.yml"
const mongoStackTimeout = 20 * time.Minute

func composeFixture(t *testing.T, name string) []byte {
	t.Helper()

	path := filepath.Join(repoRoot(t), "tests", "compose", name)
	data, err := os.ReadFile(path)
	require.NoError(t, err,
		"the compose fixture at %s is the single source of truth for this bridge-leak regression: the test "+
			"must consume the real file on disk, never an inlined copy of its YAML, so that editing or moving "+
			"the fixture fails loudly here instead of silently drifting away from what the regression covers",
		path)
	require.NotEmpty(t, data,
		"compose fixture %s is empty — an empty manifest makes `compose up` a no-op, which would leave every "+
			"downstream bridge assertion vacuously satisfied", path)

	return data
}

func TestComposeNetworklessFixtureContract(t *testing.T) {
	var manifest struct {
		Services map[string]struct {
			Image string   `yaml:"image"`
			Ports []string `yaml:"ports"`
		} `yaml:"services"`
		Networks map[string]any `yaml:"networks"`
		Volumes  map[string]any `yaml:"volumes"`
	}

	data := composeFixture(t, networklessComposeFixture)
	require.NoError(t, yaml.Unmarshal(data, &manifest),
		"compose fixture %s must stay parseable YAML — bubble's own preflight unmarshals it with the same "+
			"gopkg.in/yaml.v3 decoder, so a fixture that fails to parse here would fail `compose up` too",
		networklessComposeFixture)

	require.Empty(t, manifest.Networks,
		"compose fixture %s must declare NO top-level networks key: its absence is what makes the services "+
			"land on the implicit <project>_default network, which is the exact network whose br-<id> bridge "+
			"leaked. Adding a top-level networks key here would route the stack through the declared-network "+
			"override path instead and silently turn the bridge-leak regression into a different test",
		networklessComposeFixture)

	require.Contains(t, manifest.Services, "mongodb",
		"compose fixture %s must declare the mongodb service — without at least one service, `compose up` "+
			"never creates the project network and there is no bridge to reclaim", networklessComposeFixture)

	mongodb := manifest.Services["mongodb"]

	require.NotEmpty(t, mongodb.Image,
		"the mongodb service in %s must pin a real, pullable image: the reclaim test only reaches the network "+
			"teardown path if `compose up` gets far enough to actually start the stack", networklessComposeFixture)

	require.NotEmpty(t, mongodb.Ports,
		"the mongodb service in %s must publish a host port — this fixture is deliberately the heavier, "+
			"realistic stack (published port, named volume, container_name, restart policy) that the one-line "+
			"nginx:alpine manifests in compose_test.go do not cover", networklessComposeFixture)

	require.NotEmpty(t, manifest.Volumes,
		"compose fixture %s must declare a named volume — it is why this test tears down with "+
			"`compose down --volumes` and why the in-loop plain `compose down` leaves a realistic repeat cycle",
		networklessComposeFixture)
}

func TestIntegration_ComposeNetworklessBridgeReclaim(t *testing.T) {
	requireRealVM(t)

	fixture := composeFixture(t, networklessComposeFixture)

	bin := buildBinary(t)
	proj := scratchProject(t)
	require.NoError(t, os.WriteFile(filepath.Join(proj, "compose.yaml"), fixture, 0o644),
		"the fixture bytes read from disk must be written into the scratch project as compose.yaml so bubble's "+
			"ordinary compose discovery (compose.yaml → compose.yml → docker-compose.yml) picks them up: a file "+
			"literally named %s is never auto-discovered", networklessComposeFixture)

	name, err := naming.NameWithPostfix(proj)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)

	netName := network.ComposeNetwork(name)
	bridge := nerdctlBridgeName(netName)

	t.Cleanup(func() {
		out, err := runBubble(t, bin, proj, "compose", "down", "--volumes")
		t.Logf("teardown: bubble compose down --volumes (%v): %s", err, strings.TrimSpace(out))
		out, err = runBubble(t, bin, proj, "destroy")
		t.Logf("teardown: bubble destroy (%v): %s", err, strings.TrimSpace(out))
		_ = os.RemoveAll(cfg.SandboxDir)
	})

	for cycle := 1; cycle <= 2; cycle++ {
		up, err := runBubbleTimeout(t, bin, proj, mongoStackTimeout, "compose", "up")
		require.NoError(t, err,
			"cycle %d: a compose file with no top-level networks key must come up cleanly on every cycle — "+
				"cycle 2 failing where cycle 1 succeeded is the exact reported bridge-leak symptom: %s",
			cycle, up)

		require.NotContains(t, up, "already has an IP address different from",
			"cycle %d: this is the CNI failure a leaked %s link produces when the stale bridge still holds the "+
				"previous /24 and collides with the freshly allocated subnet of the recreated network: %s",
			cycle, bridge, up)

		require.NotContains(t, up, "left a stale",
			"cycle %d: this substring is the user-facing staleBridgeRemediation diagnostic from "+
				"internal/vm/compose.go — with the loopback plugin appended the leak never happens, so the user "+
				"must never see it, and it must not appear even though compose up's own output is now classified "+
				"for that signature: %s", cycle, up)

		ps, err := runBubble(t, bin, proj, "compose", "ps")
		require.NoError(t, err, "cycle %d: bubble compose ps must succeed host-side: %s", cycle, ps)
		t.Logf("cycle %d: bubble compose ps:\n%s", cycle, strings.TrimSpace(ps))
		require.Contains(t, ps, "mongodb",
			"cycle %d: compose ps must list the mongodb service from the network-less fixture: %s", cycle, ps)
		require.Contains(t, ps, composeRunningStatus,
			"cycle %d: the mongodb service must report %s after compose up — nerdctl's compose ps STATUS column "+
				"reports the container state verbatim (running/exited/created), never Docker Compose v1's Up: %s",
			cycle, composeRunningStatus, ps)

		linkUp, _ := vmExec(t, name, "ip link show "+bridge+" 2>&1")
		require.NotContains(t, linkUp, "does not exist",
			"cycle %d: the %s bridge for network %s must EXIST while the stack is up — this is the anti-vacuity "+
				"guard: if the bridge name were mis-derived, the post-down `does not exist` assertion would pass "+
				"while a real leak went undetected: %s", cycle, bridge, netName, linkUp)
		require.Contains(t, linkUp, bridge,
			"cycle %d: `ip link show %s` must name the bridge back while the stack is up, proving the derived "+
				"name matches the link nerdctl actually created for %s: %s", cycle, bridge, netName, linkUp)

		down, err := runBubble(t, bin, proj, "compose", "down")
		require.NoError(t, err,
			"cycle %d: a plain compose down (no --volumes, so the next cycle reuses the named volume exactly as "+
				"a user's repeat cycle would) must tear the stack and its network down: %s", cycle, down)

		linkDown, _ := vmExec(t, name, "ip link show "+bridge+" 2>&1")
		require.Contains(t, linkDown, "does not exist",
			"cycle %d: compose down must leave NO %s link behind — nerdctl reads the bridge interface name from "+
				"plugins[0] only, so the loopback CNI plugin has to stay APPENDED (bridge stays at plugins[0]) or "+
				"`nerdctl network rm` silently skips host-bridge teardown and leaks the link into the next up: %s",
			cycle, bridge, linkDown)
	}

	networks, _ := vmExec(t, name, "sudo nerdctl network ls 2>&1")
	require.NotContains(t, networks, netName,
		"a completed compose down must remove the project network %s itself, not just its containers — a "+
			"surviving network is what leaves the br-<id> link behind for the next up to collide with: %s",
		netName, networks)
}
