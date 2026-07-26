package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
)

func TestComposeCmd_RegisteredOnRoot(t *testing.T) {
	var found bool
	for _, c := range rootCmd.Commands() {
		if c.Name() == "compose" {
			found = true
			break
		}
	}
	require.True(t, found, "compose command group must be registered on rootCmd")
}

func TestComposeUp_UnknownFlagRejected(t *testing.T) {
	_, err := execRoot(t, []string{"compose", "up", "--nope"})
	require.Error(t, err, "an unknown flag must be rejected by cobra — no passthrough (D-06)")
}

func TestComposeDown_UnknownFlagRejected(t *testing.T) {
	_, err := execRoot(t, []string{"compose", "down", "--nope"})
	require.Error(t, err, "an unknown flag must be rejected by cobra — no passthrough (D-06)")
}

func TestComposeDown_VolumesFlagThreaded(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origDown, origResolve := checkPreflight, newConfig, ensureVM, composeDown, composeResolveFile
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVM, composeDown, composeResolveFile = origPreflight, origNewConfig, origEnsure, origDown, origResolve
		composeFileFlag = ""
		composeDownVolumes = false
	})

	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	t.Chdir(tmp)

	require.NoError(t, os.WriteFile(filepath.Join(tmp, "compose.yml"), []byte("services:\n  api:\n    image: nginx\n"), 0o644))

	checkPreflight = func() error { return nil }
	newConfig = config.New
	ensureVM = func(name string, cfg config.Config, projectDir string) error { return nil }

	var capturedRel string
	var capturedDrop bool
	composeDown = func(vmName string, cfg config.Config, projectDir, vmRelComposeFile string, dropVolumes bool) error {
		capturedRel = vmRelComposeFile
		capturedDrop = dropVolumes
		return nil
	}

	_, err := execRoot(t, []string{"compose", "down", "--file", "compose.yml", "--volumes"})
	require.NoError(t, err)
	require.Equal(t, "compose.yml", capturedRel, "the explicit -f file must be threaded through as the VM-relative compose file")
	require.True(t, capturedDrop, "--volumes must thread dropVolumes=true through to vm.ComposeDown")
}

func TestComposeUp_ExplicitFileRecordedAndThreaded(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origUp := checkPreflight, newConfig, ensureVM, composeUp
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVM, composeUp = origPreflight, origNewConfig, origEnsure, origUp
		composeFileFlag = ""
		composeUpNoSync = false
	})

	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	t.Chdir(tmp)

	require.NoError(t, os.WriteFile(filepath.Join(tmp, "compose.yml"), []byte("services:\n  api:\n    image: nginx\n"), 0o644))

	checkPreflight = func() error { return nil }
	newConfig = config.New
	ensureVM = func(name string, cfg config.Config, projectDir string) error { return nil }

	var capturedRel string
	var capturedNoSync bool
	composeUp = func(vmName string, cfg config.Config, projectDir, vmRelComposeFile string, noSync bool) error {
		capturedRel = vmRelComposeFile
		capturedNoSync = noSync
		return nil
	}

	_, err := execRoot(t, []string{"compose", "up", "--file", "compose.yml"})
	require.NoError(t, err)
	require.Equal(t, "compose.yml", capturedRel, "the explicit -f file must be threaded through as the VM-relative compose file")
	require.False(t, capturedNoSync)
}

func TestComposeUp_FailingPreflightSkipsAllVMWork(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origUp := checkPreflight, newConfig, ensureVM, composeUp
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVM, composeUp = origPreflight, origNewConfig, origEnsure, origUp
		composeFileFlag = ""
		composeUpNoSync = false
	})

	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	t.Chdir(tmp)

	require.NoError(t, os.WriteFile(filepath.Join(tmp, "compose.yaml"), []byte("services:\n  api:\n    build: .\n"), 0o644))

	checkPreflight = func() error { return nil }
	newConfig = config.New
	ensureVM = func(name string, cfg config.Config, projectDir string) error {
		t.Fatal("ensureVM must not be called when the compose preflight fails (D-04)")
		return nil
	}
	composeUp = func(vmName string, cfg config.Config, projectDir, vmRelComposeFile string, noSync bool) error {
		t.Fatal("composeUp must not be called when the compose preflight fails (D-04)")
		return nil
	}

	_, err := execRoot(t, []string{"compose", "up"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "uses build:", "a build: offender must surface host-side before any VM work")
}
