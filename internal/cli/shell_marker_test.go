package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
)

// The resolved -f path is written verbatim as line 4 of the image-built
// marker, which markerLine reads back positionally. A macOS filename may
// contain a newline, and one here shifts every reader by a line — the same
// round-trip hazard the --preset preflight guards, reached through a different
// door that had no check at all.
func TestShellCmd_DockerfilePathRejectsALineBreak(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origEnter := checkPreflight, newConfig, ensureVM, enterVMShell
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVM, enterVMShell = origPreflight, origNewConfig, origEnsure, origEnter
		dockerfileFlag = ""
	})

	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	t.Chdir(tmp)

	checkPreflight = func() error { return nil }
	newConfig = config.New
	reachedVM := false
	ensureVM = func(name string, cfg config.Config, projectDir string) error { reachedVM = true; return nil }
	enterVMShell = func(name string, cfg config.Config, projectDir string, networkName string) error { return nil }

	for _, rel := range []string{"My\nDockerfile", "My\rDockerfile"} {
		dockerfileFlag = ""
		reachedVM = false
		require.NoError(t, os.WriteFile(filepath.Join(tmp, rel), []byte("FROM debian:bookworm-slim\n"), 0o644))

		_, err := execRoot(t, []string{"shell", "-f", rel})
		require.Error(t, err, "%q must not reach the marker", rel)
		require.Contains(t, err.Error(), "image-built marker")
		require.False(t, reachedVM, "the check must fail host-side, before ensureVM")
	}
}
