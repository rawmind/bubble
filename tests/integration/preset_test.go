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

// probeShellTimeout bounds a single in-VM probe step. Image builds inside the
// Lima VM pull from a registry on a cold cache, so this is generous.
const probeShellTimeout = 15 * time.Minute

// limaShell runs a script inside the named Lima VM and returns its combined
// output. It mirrors the argv shape of internal/vm/exec.go's runShellExec
// (`limactl shell <name> -- sh -lc <script>`) but lives test-side: the
// integration package must not reach into internal/vm's unexported seams.
func limaShell(t *testing.T, vmName string, script string) (string, error) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), probeShellTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "limactl", "shell", vmName, "--", "sh", "-lc", script)
	cmd.Env = os.Environ()
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// TestIntegration_LocalFromResolves settles the phase's top-ranked runtime
// unknown (19-RESEARCH.md Pitfall 1 / Open Question 1 / Assumption A1): does
// BuildKit inside bubble's Lima VM resolve a `FROM` that names a tag built
// moments earlier in that same VM?
//
// nerdctl documents that BuildKit's OCI worker cannot use containerd-managed
// images as base images, and that buildkitd defaults to the `buildkit`
// namespace when CONTAINERD_NAMESPACE is unset — while bubble invokes
// `sudo nerdctl build` with no --namespace (so, `default`). If that mismatch is
// live on this VM, decision D-14's two-stage `bubble shell -f --preset` build
// cannot work as specified and plan 19-04 must take one of three documented
// fallbacks.
//
// This test answers the question with evidence rather than inference. Read the
// labelled `=== STAGE1 ===` / `=== STAGE2 ===` / `=== NERDCTL INFO ===` /
// `=== BUILDKITD CONFIG ===` blocks in `make test-integration` output.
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

	// Bring the VM up once so a provisioned VM with containerd/nerdctl exists.
	up := enterShell(t, bin, proj, "true")
	require.NotContains(t, up, "Failed to copy Dockerfile into VM", up)

	t.Cleanup(func() {
		out, err := limaShell(t, name, "sudo rm -rf /tmp/bubble-probe-1 /tmp/bubble-probe-2")
		t.Logf("teardown: removing probe build contexts (%v): %s", err, strings.TrimSpace(out))
	})

	// Stage 1 — build a trivial image and tag it locally.
	stage1Out, stage1Err := limaShell(t, name, `set -e
rm -rf /tmp/bubble-probe-1
mkdir -p /tmp/bubble-probe-1
cat > /tmp/bubble-probe-1/Dockerfile <<'PROBE_DOCKERFILE'
FROM alpine:3.20
RUN echo probe-stage-one > /probe-one
PROBE_DOCKERFILE
sudo nerdctl build -t bubble-probe-base /tmp/bubble-probe-1`)
	t.Logf("=== STAGE1 === (err=%v)\n%s", stage1Err, stage1Out)

	// Stage 2 — the actual question: does `FROM bubble-probe-base` resolve to
	// the tag stage 1 just wrote into this VM's local image store?
	stage2Out, stage2Err := limaShell(t, name, `set -e
rm -rf /tmp/bubble-probe-2
mkdir -p /tmp/bubble-probe-2
cat > /tmp/bubble-probe-2/Dockerfile <<'PROBE_DOCKERFILE'
FROM bubble-probe-base
RUN cat /probe-one
PROBE_DOCKERFILE
sudo nerdctl build -t bubble-probe-final /tmp/bubble-probe-2`)
	t.Logf("=== STAGE2 === (err=%v)\n%s", stage2Err, stage2Out)

	// Diagnostics are captured regardless of outcome — a green run still needs
	// to record which worker/namespace made it green.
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

	require.NoError(t, stage2Err, localFromFailureMessage(stage2Out))

	require.Contains(t, stage2Out, "probe-stage-one",
		"stage 2 built, but it must demonstrably consume stage 1's layer content (`RUN cat /probe-one`); output:\n%s", stage2Out)
}

// customDockerfileEndingOnRoot is the D-15 trap in its sharpest form: a user
// Dockerfile that satisfies the run contract (the run user exists and owns a
// writable home) but whose FINAL instruction is `USER root`. If stage 2 does
// not re-assert `USER <run-user>` before the preset layers, every preset
// artifact lands root-owned and the sandbox's non-root run user cannot use it.
//
// The base image reference is the one the embedded template pins, so stage 1
// probes green and the preset's npm install has a toolchain to install into.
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

// TestIntegration_PresetsWithCustomDockerfile is D-15's stated testable, and the
// verification half of T-19-04: `bubble shell -f <Dockerfile ending in USER
// root> --preset claude-code` must produce preset artifacts owned by the run
// user, not by root.
//
// Ownership is checked with `stat` rather than inferred from "the tool runs" —
// a root-owned artifact can still be executable by everyone, so a passing
// `claude --version` proves nothing about who owns it. Ownership IS the claim.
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
		// 1. The shell runs as the run user despite the Dockerfile ending on root.
		`[ "$(id -un)" = "` + runUser + `" ] && ` + userCmd,
		// 2. The preset's install artifact is present and executable.
		`claude_bin="$(command -v claude 2>/dev/null)"; [ -n "$claude_bin" ] && [ -x "$claude_bin" ] && ` + artifactCmd,
		// 3. The preset's credential directory is owned by the run user — the
		//    exact failure D-15 exists to prevent, asserted directly.
		`[ "$(stat -c '%U' "$HOME/.claude")" = "` + runUser + `" ] && ` + ownerCmd,
	}, "\n")

	out := enterShellWithArgs(t, bin, proj, script, "-f", "./My.Dockerfile", "--preset", "claude-code")

	require.Contains(t, out, userWant,
		"the sandbox must run as %q even though the custom Dockerfile ends on `USER root` (D-15): %s", runUser, out)
	require.Contains(t, out, artifactWant,
		"the claude-code preset's install artifact must be present and executable after the two-stage build: %s", out)
	require.Contains(t, out, ownerWant,
		"the preset's credential directory must be owned by %q, not root (T-19-04): %s", runUser, out)
}

// TestIntegration_SharedPresetNamespacing is D-20/D-21 on a real VM, and the
// verification half of T-19-08: two projects bound to `bubble-shared` and
// launched with the same preset must each read and write their own credential
// directory, at the same container path, with no cross-project visibility.
//
// It also pins D-21's one-time notice: exactly once on a project's first
// namespaced launch, never again.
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

	// A's first namespaced launch: write a uniquely-identifiable marker into the
	// preset's credential directory at its container path.
	writeACmd, writeAWant := okSignal("NSWROTEA")
	outA1 := shared(projA, `printf 'from-A\n' > "$HOME/.claude/`+markerA+`" && `+writeACmd)
	require.Contains(t, outA1, writeAWant, "project A must be able to write into its own credential directory: %s", outA1)

	// B's first namespaced launch: A's marker must be invisible at the same
	// container path. If this fails, the two projects share a VM-side directory.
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
		"project B's first namespaced shared launch must emit the D-21 one-time re-login notice: %s", outB1)

	// B's second launch: its own marker persists, A's is still invisible, and
	// the notice does not reappear.
	persistBCmd, persistBWant := okSignal("NSBPERSIST")
	stillIsolatedCmd, stillIsolatedWant := okSignal("NSBSTILLISOLATED")
	outB2 := shared(projB, strings.Join([]string{
		`[ -f "$HOME/.claude/` + markerB + `" ] && ` + persistBCmd,
		`[ ! -e "$HOME/.claude/` + markerA + `" ] && ` + stillIsolatedCmd,
	}, "\n"))
	require.Contains(t, outB2, persistBWant, "project B's credential state must persist across launches: %s", outB2)
	require.Contains(t, outB2, stillIsolatedWant, "project B must still not see project A's marker: %s", outB2)
	require.NotContains(t, outB2, "bubble: warning: in the shared VM this project now keeps",
		"the D-21 notice must fire exactly once per project — a repeat reads as a recurring credential failure: %s", outB2)

	// A again: its own state survived B's session and B's marker never reached it.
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

// localFromFailureMessage turns a red stage 2 into an actionable decision
// rather than an opaque build error. The three fallbacks are quoted from
// 19-RESEARCH.md § "Pitfall 1" in preference order.
func localFromFailureMessage(stage2Out string) string {
	return strings.Join([]string{
		"BUILDKIT CANNOT RESOLVE A LOCALLY BUILT `FROM` IN THIS VM.",
		"",
		"Decision D-14's two-stage `bubble shell -f --preset` build cannot land as written.",
		"Answer the 19-01 Task 2 checkpoint with one of these three fallbacks, in preference order:",
		"",
		"  fallback-1: configure the containerd worker + `default` namespace in internal/vm/provision/setup.sh",
		"              (write /etc/buildkit/buildkitd.toml with [worker.oci] enabled = false and",
		"               [worker.containerd] enabled = true, namespace = \"default\", then restart buildkitd).",
		"              Fixes the root cause once; widest blast radius; requires verifying RESEARCH Assumption A3",
		"              (Lima re-runs `provision: mode: system` scripts on every VM start).",
		"",
		"  fallback-2: build AND consume stage 1 under `--namespace buildkit`, keeping every other nerdctl",
		"              invocation on `default`. Narrow; needs its own check that the final image still lands",
		"              in `default` where ensureShellImage / ImageExists / nerdctl run look for it.",
		"",
		"  fallback-3: replace stage 2 with `nerdctl run` + `nerdctl commit` on the `-f` path only.",
		"              Guaranteed to work; loses D-13's per-preset layer caching on that path — a real",
		"              deviation from a locked decision, so it must be confirmed, not adopted silently.",
		"",
		"Warning signs to look for in the stage 2 output below: `failed to resolve source metadata`,",
		"`pull access denied`, `docker.io/library/bubble-probe-base`.",
		"",
		"=== STAGE2 ===",
		stage2Out,
	}, "\n")
}
