//go:build integration

package integration

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/naming"
)

const olderRelease = "v0.6.1"

func buildOlderRelease(t *testing.T) string {
	t.Helper()
	root := repoRoot(t)
	if _, err := hostGit(t, root, "rev-parse", "--verify", "--quiet", olderRelease+"^{commit}"); err != nil {
		out, err := hostGit(t, root, "fetch", "--quiet", "--depth", "1", "origin", "refs/tags/"+olderRelease+":refs/tags/"+olderRelease)
		require.NoError(t, err, out)
	}
	source := t.TempDir()
	archive := filepath.Join(source, "source.tar")
	out, err := hostGit(t, root, "archive", "--format=tar", "-o", archive, olderRelease)
	require.NoError(t, err, out)
	unpacked, err := exec.Command("tar", "-xf", archive, "-C", source).CombinedOutput()
	require.NoError(t, err, "%s", unpacked)
	bin := filepath.Join(t.TempDir(), "bubble-old")
	build := exec.Command("go", "build", "-o", bin, "./cmd/bubble")
	build.Dir = source
	built, err := build.CombinedOutput()
	require.NoError(t, err, "%s", built)
	return bin
}

func TestIntegration_VMOfAnOlderReleaseKeepsWorking(t *testing.T) {
	requireRealVM(t)
	older, bin := buildOlderRelease(t), buildBinary(t)
	proj := scratchProject(t)
	require.NoError(t, os.WriteFile(filepath.Join(proj, "compose.yaml"), []byte(composeManifest), 0o644))
	name, err := naming.NameWithPostfix(proj)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)
	t.Cleanup(func() {
		out, err := exec.Command("limactl", "delete", "--force", name).CombinedOutput()
		t.Logf("teardown: limactl delete (%v): %s", err, strings.TrimSpace(string(out)))
		_ = os.RemoveAll(cfg.OutputDir())
		_ = os.RemoveAll(cfg.SandboxDir)
	})

	stdout, stderr, code := runBubbleRun(t, older, proj, "", "--", "sh", "-c", "echo old > made-by-older-release")
	require.Zero(t, code, "stdout:\n%s\nstderr:\n%s", stdout, stderr)
	out, err := runBubbleTimeout(t, older, proj, shellTimeout, "compose", "up")
	require.NoError(t, err, out)

	stdout, stderr, code = runBubbleRun(t, bin, proj, "", "--", "sh", "-c",
		"test -f made-by-older-release && curl -sS -m 30 -o /dev/null http://web/ && curl -sS -m 30 -o /dev/null https://github.com/ && sleep 4")
	require.Zero(t, code, "stdout:\n%s\nstderr:\n%s", stdout, stderr)
	require.NotContains(t, stderr, "not logged")
	out, err = runBubble(t, bin, proj, "network", "log")
	require.NoError(t, err, out)
	require.Contains(t, out, "github.com:443")

	out, err = runBubble(t, bin, proj, "compose", "down")
	require.NoError(t, err, out)
	snippet, want := okSignal("SHELLOK")
	require.Contains(t, enterShell(t, bin, proj, snippet), want)
	out, err = runBubbleTimeout(t, bin, proj, shellTimeout, "compose", "up")
	require.NoError(t, err, out)
	out, err = runBubble(t, bin, proj, "compose", "down")
	require.NoError(t, err, out)
	out, err = runBubble(t, bin, proj, "reset", "--force")
	require.NoError(t, err, out)
	require.NotContains(t, out, "was not removed")
	stdout, stderr, code = runBubbleRun(t, bin, proj, "", "--", "sh", "-c", "test ! -e made-by-older-release && curl -sS -m 30 -o /dev/null https://github.com/")
	require.Zero(t, code, "stdout:\n%s\nstderr:\n%s", stdout, stderr)
}

func TestIntegration_BrokenNetworkLogStopsNothing(t *testing.T) {
	requireRealVM(t)
	bin := buildBinary(t)
	project := reusedProject(t)
	name, err := naming.NameWithPostfix(project)
	require.NoError(t, err)
	session := []string{"--", "curl", "-sS", "-m", "30", "-o", "/dev/null", "https://github.com/"}

	stdout, stderr, code := runBubbleRun(t, bin, project, "", session...)
	require.Zero(t, code, "stdout:\n%s\nstderr:\n%s", stdout, stderr)

	const nft = `nft=$(sudo sh -c 'command -v nft') && `
	t.Cleanup(func() {
		out, err := vmExec(t, name, nft+`sudo umount "$nft"`)
		require.NoError(t, err, "the next tests need nft: %s", out)
	})
	out, err := vmExec(t, name, nft+`printf '#!/bin/sh\nexit 1\n' | sudo tee /usr/local/bin/broken-nft >/dev/null && sudo chmod 755 /usr/local/bin/broken-nft &&
sudo mount --bind /usr/local/bin/broken-nft "$nft" && ! sudo nft list tables`)
	require.NoError(t, err, out)

	stdout, stderr, code = runBubbleRun(t, bin, project, "", session...)
	require.Zero(t, code, "stdout:\n%s\nstderr:\n%s", stdout, stderr)
	require.Contains(t, stderr, "connections of this session are not logged")

	out, err = runBubble(t, bin, project, "reset", "--force")
	require.NoError(t, err, out)
	require.Contains(t, out, "the reset goes on")
	stdout, stderr, code = runBubbleRun(t, bin, project, "", session...)
	require.Zero(t, code, "stdout:\n%s\nstderr:\n%s", stdout, stderr)
}
