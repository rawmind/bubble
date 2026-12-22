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

	stdout, stderr, code := runBubbleRun(t, bin, proj, "", "--", "sh", "-c",
		"test -e config/local.json && echo VISIBLE; echo work > agent.txt && git add -A && git -c user.email=agent@example.com -c user.name=agent commit -q -m agent && echo COMMITTED")
	require.Equal(t, 0, code, "stderr: %s", stderr)
	require.NotContains(t, stdout, "VISIBLE", ".bubbleignore must keep the file out of the sandbox")
	require.Contains(t, stdout, "COMMITTED", "the agent commits the missing file as deleted")

	require.NoError(t, os.WriteFile(filepath.Join(proj, ".bubbleignore"), []byte("README-scratch.txt\n"), 0o644))

	out, err = runBubble(t, bin, proj, "export")
	require.NoError(t, err, out)
	require.Contains(t, out, "1 tracked file(s) that .bubbleignore keeps out of the sandbox are not in the patch")
	patch, err := os.ReadFile(cfg.PatchFilePath())
	require.NoError(t, err, out)
	t.Logf("patch:\n%s", patch)
	require.Contains(t, string(patch), "agent.txt")
	require.NotContains(t, string(patch), "config/local.json", "a file the sandbox never had must not be exported as deleted")

	require.NotContains(t, string(patch), "README-scratch.txt", "the export follows what the copy left out, not the changed .bubbleignore")

	out, err = runBubble(t, bin, proj, "export", "--apply")
	require.NoError(t, err, out)
	_, err = os.Stat(filepath.Join(proj, "config", "local.json"))
	require.NoError(t, err, "--apply must not delete a host file hidden by .bubbleignore")

	_, stderr, code = runBubbleRun(t, bin, proj, "", "--", "sh", "-c", "mkdir -p config && echo stub > config/local.json")
	require.Equal(t, 0, code, "stderr: %s", stderr)
	out, err = runBubble(t, bin, proj, "export", "--apply")
	require.Error(t, err, out)
	require.Contains(t, out, "changes config/local.json")
	data, err := os.ReadFile(filepath.Join(proj, "config", "local.json"))
	require.NoError(t, err)
	require.Equal(t, "{\"token\":\"host-only\"}\n", string(data), "a file the agent wrote at a hidden path must not replace the host's")
}
