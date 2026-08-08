//go:build integration

package integration

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/naming"
)

const probeShellTimeout = 15 * time.Minute

func limaShell(t *testing.T, vmName string, script string) (string, error) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), probeShellTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "limactl", "shell", vmName, "--", "sh", "-lc", script)
	cmd.Env = os.Environ()
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestIntegration_LocalFromResolves(t *testing.T) {
	requireRealVM(t)

	bin := buildBinary(t)
	proj := scratchProject(t)

	name, err := naming.NameWithPostfix(proj)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)

	t.Cleanup(func() {
		out, err := runBubble(t, bin, proj, "destroy")
		t.Logf("teardown: bubble destroy (%v): %s", err, strings.TrimSpace(out))
		_ = os.RemoveAll(cfg.OutputDir())
		_ = os.RemoveAll(cfg.SandboxDir)
	})

	up := enterShell(t, bin, proj, "true")
	require.NotContains(t, up, "Failed to copy Dockerfile into VM", up)

	t.Cleanup(func() {
		out, err := limaShell(t, name, "sudo rm -rf /tmp/bubble-probe-1 /tmp/bubble-probe-2")
		t.Logf("teardown: removing probe build contexts (%v): %s", err, strings.TrimSpace(out))
	})

	stage1Out, stage1Err := limaShell(t, name, `set -e
rm -rf /tmp/bubble-probe-1
mkdir -p /tmp/bubble-probe-1
cat > /tmp/bubble-probe-1/Dockerfile <<'PROBE_DOCKERFILE'
FROM alpine:3.20
RUN echo probe-stage-one > /probe-one
PROBE_DOCKERFILE
sudo nerdctl build -t bubble-probe-base /tmp/bubble-probe-1`)
	t.Logf("=== STAGE1 === (err=%v)\n%s", stage1Err, stage1Out)

	stage2Out, stage2Err := limaShell(t, name, `set -e
rm -rf /tmp/bubble-probe-2
mkdir -p /tmp/bubble-probe-2
cat > /tmp/bubble-probe-2/Dockerfile <<'PROBE_DOCKERFILE'
FROM bubble-probe-base
RUN cat /probe-one
PROBE_DOCKERFILE
sudo nerdctl build -t bubble-probe-final /tmp/bubble-probe-2`)
	t.Logf("=== STAGE2 === (err=%v)\n%s", stage2Err, stage2Out)
	infoOut, infoErr := limaShell(t, name, `sudo nerdctl info 2>&1 || true
echo '--- namespaces ---'
sudo nerdctl namespace ls 2>&1 || true`)
	t.Logf("=== NERDCTL INFO === (err=%v)\n%s", infoErr, infoOut)

	buildkitOut, buildkitErr := limaShell(t, name, `echo '--- systemctl cat buildkit ---'
systemctl cat buildkit 2>/dev/null || true
echo '--- /etc/buildkit/buildkitd.toml ---'
cat /etc/buildkit/buildkitd.toml 2>/dev/null || echo '(no /etc/buildkit/buildkitd.toml)'`)
	t.Logf("=== BUILDKITD CONFIG === (err=%v)\n%s", buildkitErr, buildkitOut)

	require.NoError(t, stage1Err,
		"stage 1 must build and tag bubble-probe-base before the local-FROM question is even askable; output:\n%s", stage1Out)

	require.NoError(t, stage2Err,
		"stage 2 must build successfully; output:\n%s", stage2Out)

	require.Contains(t, stage2Out, "probe-stage-one",
		"stage 2 built, but it must demonstrably consume stage 1's layer content (`RUN cat /probe-one`); output:\n%s", stage2Out)
}

const customDockerfileEndingOnRoot = `ARG RUN_USER=wanderer
FROM node:24-bookworm-slim@sha256:6f7b03f7c2c8e2e784dcf9295400527b9b1270fd37b7e9a7285cf83b6951452d
ARG RUN_USER
ENV LANG=C.UTF-8
RUN apt-get update && apt-get install -y --no-install-recommends \
  git curl ca-certificates bash sudo \
  && rm -rf /var/lib/apt/lists/*
RUN useradd -m -s /bin/bash "$RUN_USER" \
  && chown -R "$RUN_USER":"$RUN_USER" "$(npm config get prefix)/lib/node_modules" "$(npm config get prefix)/bin" "$(npm config get prefix)/share" 2>/dev/null || true
USER root
`
func TestIntegration_PresetsWithCustomDockerfile(t *testing.T) {
	requireRealVM(t)

	bin := buildBinary(t)
	proj := scratchProject(t)

	name, err := naming.NameWithPostfix(proj)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)

	t.Cleanup(func() {
		out, err := runBubble(t, bin, proj, "destroy")
		t.Logf("teardown: bubble destroy (%v): %s", err, strings.TrimSpace(out))
		_ = os.RemoveAll(cfg.OutputDir())
		_ = os.RemoveAll(cfg.SandboxDir)
	})

	dockerfile := filepath.Join(proj, "My.Dockerfile")
	require.NoError(t, os.WriteFile(dockerfile, []byte(customDockerfileEndingOnRoot), 0o644))

	runUser := config.DefaultContainerdUser
	userCmd, userWant := okSignal("PRESETRUNUSER")
	artifactCmd, artifactWant := okSignal("PRESETARTIFACT")
	ownerCmd, ownerWant := okSignal("PRESETOWNER")

	script := strings.Join([]string{
		`[ "$(id -un)" = "` + runUser + `" ] && ` + userCmd,
		`claude_bin="$(command -v claude 2>/dev/null)"; [ -n "$claude_bin" ] && [ -x "$claude_bin" ] && ` + artifactCmd,
		`[ "$(stat -c '%U' "$HOME/.claude")" = "` + runUser + `" ] && ` + ownerCmd,
	}, "\n")

	out := enterShellWithArgs(t, bin, proj, script, "-f", "./My.Dockerfile", "--preset", "claude-code")

	require.Contains(t, out, userWant,
		"the sandbox must run as %q even though the custom Dockerfile ends on `USER root`: %s", runUser, out)
	require.Contains(t, out, artifactWant,
		"the claude-code preset's install artifact must be present and executable after the two-stage build: %s", out)
	require.Contains(t, out, ownerWant,
		"the preset's credential directory must be owned by %q, not root: %s", runUser, out)
}

func TestIntegration_SharedPresetNamespacing(t *testing.T) {
	requireRealVM(t)

	bin := buildBinary(t)
	projA := scratchProject(t)
	projB := scratchProject(t)

	cfgFor := func(dir string) config.Config {
		nm, err := naming.NameWithPostfix(dir)
		require.NoError(t, err)
		c, err := config.New(nm)
		require.NoError(t, err)
		return c
	}
	cfgA, cfgB := cfgFor(projA), cfgFor(projB)
	require.NotEqual(t, cfgA.Name, cfgB.Name, "the two scratch projects must derive distinct sandbox names")

	t.Cleanup(func() {
		destroySharedBestEffort(t, bin, projA)
		for _, c := range []config.Config{cfgA, cfgB} {
			_ = os.RemoveAll(c.OutputDir())
			_ = os.RemoveAll(c.SandboxDir)
		}
	})

	const markerA = "bubble-nsmark-A.txt"
	const markerB = "bubble-nsmark-B.txt"
	shared := func(projectDir, script string) string {
		return enterShellWithArgs(t, bin, projectDir, script, "--shared", "--preset", "claude-code")
	}

	writeACmd, writeAWant := okSignal("NSWROTEA")
	outA1 := shared(projA, `printf 'from-A\n' > "$HOME/.claude/`+markerA+`" && `+writeACmd)
	require.Contains(t, outA1, writeAWant, "project A must be able to write into its own credential directory: %s", outA1)

	isolatedCmd, isolatedWant := okSignal("NSBISOLATED")
	writeBCmd, writeBWant := okSignal("NSWROTEB")
	outB1 := shared(projB, strings.Join([]string{
		`[ ! -e "$HOME/.claude/` + markerA + `" ] && ` + isolatedCmd,
		`printf 'from-B\n' > "$HOME/.claude/` + markerB + `" && ` + writeBCmd,
	}, "\n"))
	require.Contains(t, outB1, isolatedWant,
		"project B must NOT see project A's credential marker — cross-project credential bleed (T-19-08): %s", outB1)
	require.Contains(t, outB1, writeBWant, "project B must be able to write into its own credential directory: %s", outB1)
	require.Contains(t, outB1, "bubble: warning:",
		"project B's first namespaced shared launch must emit the one-time re-login notice: %s", outB1)
	persistBCmd, persistBWant := okSignal("NSBPERSIST")
	stillIsolatedCmd, stillIsolatedWant := okSignal("NSBSTILLISOLATED")
	outB2 := shared(projB, strings.Join([]string{
		`[ -f "$HOME/.claude/` + markerB + `" ] && ` + persistBCmd,
		`[ ! -e "$HOME/.claude/` + markerA + `" ] && ` + stillIsolatedCmd,
	}, "\n"))
	require.Contains(t, outB2, persistBWant, "project B's credential state must persist across launches: %s", outB2)
	require.Contains(t, outB2, stillIsolatedWant, "project B must still not see project A's marker: %s", outB2)
	require.NotContains(t, outB2, "bubble: warning: in the shared VM this project now keeps",
		"the notice must fire exactly once per project — a repeat reads as a recurring credential failure: %s", outB2)

	persistACmd, persistAWant := okSignal("NSAPERSIST")
	aIsolatedCmd, aIsolatedWant := okSignal("NSAISOLATED")
	outA2 := shared(projA, strings.Join([]string{
		`[ -f "$HOME/.claude/` + markerA + `" ] && ` + persistACmd,
		`[ ! -e "$HOME/.claude/` + markerB + `" ] && ` + aIsolatedCmd,
	}, "\n"))
	require.Contains(t, outA2, persistAWant, "project A's credential state must survive project B's session: %s", outA2)
	require.Contains(t, outA2, aIsolatedWant,
		"project A must NOT see project B's credential marker — isolation must hold in both directions: %s", outA2)
}
