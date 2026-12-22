//go:build integration

package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"bubble/internal/config"
	"bubble/internal/naming"

	"github.com/stretchr/testify/require"
)

func TestIntegration_ExportKeepsTrackedFilesHiddenByBubbleignore(t *testing.T) {
	requireRealVM(t)

	bin := buildBinary(t)
	proj := scratchProject(t)
	require.NoError(t, os.MkdirAll(filepath.Join(proj, "config"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(proj, "config", "local.json"), []byte("{\"token\":\"host-only\"}\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(proj, ".bubbleignore"), []byte("config/local.json\n"), 0o644))
	out, err := hostGit(t, proj, "add", "-A")
	require.NoError(t, err, out)
	out, err = hostGit(t, proj, "commit", "-q", "-m", "tracked file hidden from the sandbox")
	require.NoError(t, err, out)

	name, err := naming.NameWithPostfix(proj)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)
	t.Cleanup(func() {
		out, derr := runBubble(t, bin, proj, "destroy")
		t.Logf("teardown: bubble destroy (%v): %s", derr, strings.TrimSpace(out))
		_ = os.RemoveAll(cfg.OutputDir())
		_ = os.RemoveAll(cfg.SandboxDir)
	})

	stdout, stderr, code := runBubbleRun(t, bin, proj, "", "--", "sh", "-c", "test -e config/local.json && echo VISIBLE; echo work > agent.txt")
	require.Equal(t, 0, code, "stderr: %s", stderr)
	require.NotContains(t, stdout, "VISIBLE", ".bubbleignore must keep the file out of the sandbox")

	out, err = runBubble(t, bin, proj, "export")
	require.NoError(t, err, out)
	patch, err := os.ReadFile(cfg.PatchFilePath())
	require.NoError(t, err, out)
	t.Logf("patch:\n%s", patch)
	require.Contains(t, string(patch), "agent.txt")
	require.NotContains(t, string(patch), "config/local.json", "a file the sandbox never had must not be exported as deleted")

	out, err = runBubble(t, bin, proj, "export", "--apply")
	require.NoError(t, err, out)
	_, err = os.Stat(filepath.Join(proj, "config", "local.json"))
	require.NoError(t, err, "--apply must not delete a host file hidden by .bubbleignore")
}
