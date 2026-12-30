//go:build integration

package integration

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIntegration_NetworkLogShowsAllowedAndBlockedSites(t *testing.T) {
	requireRealVM(t)
	bin := buildBinary(t)
	project := reusedProject(t)

	home, err := os.UserHomeDir()
	require.NoError(t, err)
	dir := filepath.Join(home, ".config", "bubble", "workspaces")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	name := fmt.Sprintf("bubble-it-%d", os.Getpid())
	file, err := os.OpenFile(filepath.Join(dir, name+".yaml"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Remove(file.Name()) })
	_, err = fmt.Fprintf(file, "main: %q\nallow: [github.com]\n", project)
	require.NoError(t, err)
	require.NoError(t, file.Close())

	stdout, stderr, code := runBubbleRun(t, bin, project, "", "--ws", name, "--", "sh", "-c",
		"curl -sS -m 30 -o /dev/null https://github.com/ || exit 1; ! curl -sS -m 30 -o /dev/null https://example.com/")
	require.Zero(t, code, "stdout:\n%s\nstderr:\n%s", stdout, stderr)

	out, err := runBubble(t, bin, project, "network", "log", "--ws", name)
	require.NoError(t, err, out)
	require.Regexp(t, `allowed .*github\.com:443`, out)
	require.Regexp(t, `blocked .*example\.com:443`, out)
}
