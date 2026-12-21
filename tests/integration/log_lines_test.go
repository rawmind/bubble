//go:build integration

package integration

import (
	"fmt"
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

const noisyLimactl = `#!/bin/sh
if [ "$1" = shell ]; then
  echo hit >> %q
  echo 'time="x" level=error msg="forward signal child exited" error="ttrpc: closed"' >&2
fi
exec %q "$@"
`

func TestIntegration_LogLinesDoNotConfuseBubble(t *testing.T) {
	requireRealVM(t)
	bin := buildBinary(t)
	proj := scratchProject(t)
	name, err := naming.NameWithPostfix(proj)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)
	quietPath := os.Getenv("PATH")
	t.Cleanup(func() {
		require.NoError(t, os.Setenv("PATH", quietPath))
		destroySharedBestEffort(t, bin, proj)
		_ = os.RemoveAll(cfg.OutputDir())
		_ = os.RemoveAll(cfg.SandboxDir)
	})
	limactl, err := exec.LookPath("limactl")
	require.NoError(t, err)
	dir := t.TempDir()
	hits := filepath.Join(dir, "hits")
	script := fmt.Sprintf(noisyLimactl, hits, limactl)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "limactl"), []byte(script), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+quietPath)

	for _, args := range [][]string{
		{"run", "--shared", "--", "echo", "it works"},
		{"status"},
		{"ls"},
	} {
		out, err, _ := bubbleWithin(t, 6*time.Minute, bin, proj, args...)
		require.NoError(t, err, out)
	}
	require.FileExists(t, hits)

	cmd := exec.Command(bin, "destroy", "--shared")
	cmd.Dir = proj
	cmd.Stdin = strings.NewReader("y\n")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "a log line must not count as a live session: %s", out)
}
