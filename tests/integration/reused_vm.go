//go:build integration

package integration

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/naming"
	"bubble/internal/vm"
)

var reusedRoot string

const emptySandboxScript = `set -eu
for attempt in 1 2 3 4 5; do
	left=$(sudo nerdctl ps -aq)
	[ -n "$left" ] || break
	sudo nerdctl rm -f $left >/dev/null || sleep 1
done
sudo nerdctl network prune -f >/dev/null
sudo nerdctl volume ls -q | xargs -r sudo nerdctl volume rm -f >/dev/null
sudo rm -rf "$HOME/workspace" "$HOME/.bubble-populated" /var/lib/bubble/compose
test -z "$(sudo nerdctl ps -aq)$(sudo nerdctl volume ls -q)"
echo EMPTIED`

func reusedProject(t *testing.T) string {
	t.Helper()
	if reusedRoot == "" {
		root, err := os.MkdirTemp("", "bubble-it-project")
		require.NoError(t, err)
		reusedRoot, err = filepath.EvalSymlinks(root)
		require.NoError(t, err)
	}
	dir := filepath.Join(reusedRoot, "project")
	require.NoError(t, os.RemoveAll(dir))
	require.NoError(t, os.Mkdir(dir, 0o755))
	name, err := naming.NameWithPostfix(dir)
	require.NoError(t, err)
	emptyVM(t, name)
	initScratchProject(t, dir)
	return dir
}

func emptySharedVM(t *testing.T) {
	t.Helper()
	emptyVM(t, vm.SharedVMName)
}

func emptyVM(t *testing.T, name string) {
	t.Helper()
	cfg, err := config.New(name)
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(cfg.OutputDir()))
	if !slices.Contains(listBubbleInstanceNames(), name) {
		require.NoError(t, os.RemoveAll(cfg.SandboxDir))
		return
	}
	out, err := exec.Command("limactl", "shell", "--workdir", "/", name, "--", "sh", "-c", emptySandboxScript).CombinedOutput()
	if err != nil {
		t.Logf("could not empty %s (%v), so it is replaced: %s", name, err, out)
		out, err = exec.Command("limactl", "delete", "--force", name).CombinedOutput()
		require.NoError(t, err, "%s", out)
		require.NoError(t, os.RemoveAll(cfg.SandboxDir))
		return
	}
	entries, err := os.ReadDir(cfg.SandboxDir)
	if !errors.Is(err, fs.ErrNotExist) {
		require.NoError(t, err)
	}
	kept := []string{cfg.ImageBuiltMarkerPath(), cfg.RunUserIDsCachePath(), cfg.SharedCredentialsMarkerPath()}
	for _, e := range entries {
		if path := filepath.Join(cfg.SandboxDir, e.Name()); !slices.Contains(kept, path) {
			require.NoError(t, os.RemoveAll(path))
		}
	}
}
