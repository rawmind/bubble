//go:build integration

package integration

import (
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

const hangOnImageInspectSSH = `#!/bin/sh
for arg in "$@"; do
  case "$arg" in
  *"image inspect"*) echo hit >> "$STUCK_SSH_LOG"; exec sleep 900 ;;
  esac
done
exec /usr/bin/ssh "$@"
`

const failingSetupLimactl = `#!/bin/sh
if [ "$1" = create ]; then
  sed 's/^\( *\)touch \/var\/lib\/bubble\/.setup-complete$/\1echo "E: injected setup failure"; exit 7/' | "$REAL_LIMACTL" "$@"
  exit $?
fi
exec "$REAL_LIMACTL" "$@"
`

func stuckWaitProject(t *testing.T, bin string) (string, string) {
	t.Helper()
	proj := scratchProject(t)
	name, err := naming.NameWithPostfix(proj)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)
	t.Cleanup(func() {
		out, derr := exec.Command("limactl", "delete", "--force", name).CombinedOutput()
		t.Logf("teardown: limactl delete (%v): %s", derr, strings.TrimSpace(string(out)))
		_ = os.RemoveAll(cfg.OutputDir())
		_ = os.RemoveAll(cfg.SandboxDir)
	})
	return proj, name
}

func TestIntegration_StatusStopsWhenTheVMStopsAnswering(t *testing.T) {
	requireRealVM(t)
	bin := buildBinary(t)
	proj, name := stuckWaitProject(t, bin)
	_, stderr, code := runBubbleRun(t, bin, proj, "", "--", "true")
	require.Equal(t, 0, code, stderr)

	fake := t.TempDir()
	hits := filepath.Join(fake, "hits")
	require.NoError(t, os.WriteFile(filepath.Join(fake, "ssh"), []byte(hangOnImageInspectSSH), 0o755))
	t.Setenv("STUCK_SSH_LOG", hits)
	t.Setenv("PATH", fake+string(os.PathListSeparator)+os.Getenv("PATH"))

	out, err, took := bubbleWithin(t, 4*time.Minute, bin, proj, "status")
	require.FileExists(t, hits, "the VM was never made to stop answering, so this proved nothing")
	require.Error(t, err)
	require.Contains(t, out, "limactl stop --force "+name)
	require.Less(t, took, 2*time.Minute)
}

func TestIntegration_FailedSetupStopsTheWait(t *testing.T) {
	requireRealVM(t)
	bin := buildBinary(t)
	proj, name := stuckWaitProject(t, bin)
	real, err := exec.LookPath("limactl")
	require.NoError(t, err)
	fake := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(fake, "limactl"), []byte(failingSetupLimactl), 0o755))
	t.Setenv("REAL_LIMACTL", real)
	t.Setenv("PATH", fake+string(os.PathListSeparator)+os.Getenv("PATH"))

	out, err, took := bubbleWithin(t, 15*time.Minute, bin, proj, "run", "--", "true")
	require.Error(t, err)
	require.Contains(t, out, "E: injected setup failure", "the error must show the end of the setup log")
	require.Contains(t, out, "the setup inside sandbox VM "+name+" failed")
	require.Contains(t, out, "limactl delete --force "+name)
	require.Less(t, took, 10*time.Minute)
}
