package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/naming"
	"bubble/internal/vm"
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

func TestComposeLogs_UnknownFlagRejected(t *testing.T) {
	_, err := execRoot(t, []string{"compose", "logs", "--nope"})
	require.Error(t, err, "an unknown flag must be rejected by cobra — no passthrough (D-06)")
}

func TestComposeLogs_ExcessPositionalRejected(t *testing.T) {
	_, err := execRoot(t, []string{"compose", "logs", "a", "b"})
	require.Error(t, err, "logs takes at most one service positional (MaximumNArgs(1))")
}

func TestComposeLogs_FollowTailServiceThreaded(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origLogs, origResolve := checkPreflight, newConfig, ensureVM, composeLogs, composeResolveFile
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVM, composeLogs, composeResolveFile = origPreflight, origNewConfig, origEnsure, origLogs, origResolve
		composeFileFlag = ""
		composeLogsFollow = false
		composeLogsTail = 0
	})

	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	t.Chdir(tmp)

	require.NoError(t, os.WriteFile(filepath.Join(tmp, "compose.yml"), []byte("services:\n  api:\n    image: nginx\n"), 0o644))

	checkPreflight = func() error { return nil }
	newConfig = config.New
	ensureVM = func(name string, cfg config.Config, projectDir string) error { return nil }

	var capturedRel, capturedSvc string
	var capturedFollow bool
	var capturedTail int
	composeLogs = func(vmName string, cfg config.Config, vmRelComposeFile, service string, follow bool, tail int) error {
		capturedRel = vmRelComposeFile
		capturedSvc = service
		capturedFollow = follow
		capturedTail = tail
		return nil
	}

	_, err := execRoot(t, []string{"compose", "logs", "--file", "compose.yml", "--follow", "--tail", "50", "api"})
	require.NoError(t, err)
	require.Equal(t, "compose.yml", capturedRel, "the explicit --file must thread through as the VM-relative compose file")
	require.Equal(t, "api", capturedSvc, "the service positional must thread through")
	require.True(t, capturedFollow, "--follow must thread follow=true through to vm.ComposeLogs")
	require.Equal(t, 50, capturedTail, "--tail must thread through to vm.ComposeLogs")
}

func TestComposeLogs_DashFMeansFollowNotFile(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origLogs, origResolve := checkPreflight, newConfig, ensureVM, composeLogs, composeResolveFile
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVM, composeLogs, composeResolveFile = origPreflight, origNewConfig, origEnsure, origLogs, origResolve
		composeFileFlag = ""
		composeLogsFollow = false
		composeLogsTail = 0
	})

	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	t.Chdir(tmp)

	require.NoError(t, os.WriteFile(filepath.Join(tmp, "compose.yaml"), []byte("services:\n  api:\n    image: nginx\n"), 0o644))

	checkPreflight = func() error { return nil }
	newConfig = config.New
	ensureVM = func(name string, cfg config.Config, projectDir string) error { return nil }

	var capturedFollow bool
	composeLogs = func(vmName string, cfg config.Config, vmRelComposeFile, service string, follow bool, tail int) error {
		capturedFollow = follow
		return nil
	}

	_, err := execRoot(t, []string{"compose", "logs", "-f"})
	require.NoError(t, err)
	require.True(t, capturedFollow, "-f on logs must mean --follow, not --file (the --file flag is long-only on logs to avoid the -f collision)")
}

func TestComposePs_PositionalRejected(t *testing.T) {
	_, err := execRoot(t, []string{"compose", "ps", "extra"})
	require.Error(t, err, "ps takes no positional args (cobra.NoArgs)")
}

func TestComposePs_UnknownFlagRejected(t *testing.T) {
	_, err := execRoot(t, []string{"compose", "ps", "--anything"})
	require.Error(t, err, "ps exposes no flags beyond --file — unknown flags rejected (D-06)")
}

func TestComposeRestart_ExcessPositionalRejected(t *testing.T) {
	_, err := execRoot(t, []string{"compose", "restart", "a", "b"})
	require.Error(t, err, "restart takes at most one service positional (MaximumNArgs(1))")
}

func TestComposeRestart_ServiceThreaded(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origRestart, origResolve := checkPreflight, newConfig, ensureVM, composeRestart, composeResolveFile
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVM, composeRestart, composeResolveFile = origPreflight, origNewConfig, origEnsure, origRestart, origResolve
		composeFileFlag = ""
	})

	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	t.Chdir(tmp)

	require.NoError(t, os.WriteFile(filepath.Join(tmp, "compose.yml"), []byte("services:\n  api:\n    image: nginx\n"), 0o644))

	checkPreflight = func() error { return nil }
	newConfig = config.New
	ensureVM = func(name string, cfg config.Config, projectDir string) error { return nil }

	var capturedRel, capturedSvc string
	composeRestart = func(vmName string, cfg config.Config, vmRelComposeFile, service string) error {
		capturedRel = vmRelComposeFile
		capturedSvc = service
		return nil
	}

	_, err := execRoot(t, []string{"compose", "restart", "--file", "compose.yml", "db"})
	require.NoError(t, err)
	require.Equal(t, "compose.yml", capturedRel, "the explicit --file must thread through as the VM-relative compose file")
	require.Equal(t, "db", capturedSvc, "the service positional must thread through to vm.ComposeRestart")
}

func TestComposeRestart_NoServiceThreadsEmpty(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origRestart, origResolve := checkPreflight, newConfig, ensureVM, composeRestart, composeResolveFile
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVM, composeRestart, composeResolveFile = origPreflight, origNewConfig, origEnsure, origRestart, origResolve
		composeFileFlag = ""
	})

	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	t.Chdir(tmp)

	require.NoError(t, os.WriteFile(filepath.Join(tmp, "compose.yaml"), []byte("services:\n  api:\n    image: nginx\n"), 0o644))

	checkPreflight = func() error { return nil }
	newConfig = config.New
	ensureVM = func(name string, cfg config.Config, projectDir string) error { return nil }

	var capturedSvc string
	sentinel := "unset"
	capturedSvc = sentinel
	composeRestart = func(vmName string, cfg config.Config, vmRelComposeFile, service string) error {
		capturedSvc = service
		return nil
	}

	_, err := execRoot(t, []string{"compose", "restart"})
	require.NoError(t, err)
	require.Equal(t, "", capturedSvc, "no service positional must thread an empty service so ALL services restart (COMPOSE-07)")
}

func TestComposePs_Threaded(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origPs, origResolve := checkPreflight, newConfig, ensureVM, composePs, composeResolveFile
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVM, composePs, composeResolveFile = origPreflight, origNewConfig, origEnsure, origPs, origResolve
		composeFileFlag = ""
	})

	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	t.Chdir(tmp)

	require.NoError(t, os.WriteFile(filepath.Join(tmp, "compose.yml"), []byte("services:\n  api:\n    image: nginx\n"), 0o644))

	checkPreflight = func() error { return nil }
	newConfig = config.New
	ensureVM = func(name string, cfg config.Config, projectDir string) error { return nil }

	var capturedRel string
	composePs = func(vmName string, cfg config.Config, vmRelComposeFile string) error {
		capturedRel = vmRelComposeFile
		return nil
	}

	_, err := execRoot(t, []string{"compose", "ps", "--file", "compose.yml"})
	require.NoError(t, err)
	require.Equal(t, "compose.yml", capturedRel, "the explicit --file must thread through as the VM-relative compose file")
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

func TestCompose_SharedBindingRefusesEverySubcommand(t *testing.T) {
	subcommands := map[string][]string{
		"up":      {"compose", "up"},
		"down":    {"compose", "down"},
		"logs":    {"compose", "logs"},
		"ps":      {"compose", "ps"},
		"restart": {"compose", "restart"},
	}

	for label, argv := range subcommands {
		t.Run(label+" refuses a shared-bound project with zero VM work", func(t *testing.T) {
			origPreflight, origNewConfig, origEnsure := checkPreflight, newConfig, ensureVM
			origUp, origDown, origLogs, origPs, origRestart := composeUp, composeDown, composeLogs, composePs, composeRestart
			t.Cleanup(func() {
				checkPreflight, newConfig, ensureVM = origPreflight, origNewConfig, origEnsure
				composeUp, composeDown, composeLogs, composePs, composeRestart = origUp, origDown, origLogs, origPs, origRestart
			})

			t.Setenv("HOME", t.TempDir())

			cwd, err := os.Getwd()
			require.NoError(t, err)
			name, err := naming.NameWithPostfix(cwd)
			require.NoError(t, err)
			cfg, err := config.New(name)
			require.NoError(t, err)
			require.NoError(t, config.WriteBinding(cfg, config.Binding{VM: vm.SharedVMName, Mode: config.BindingModeShared}))

			checkPreflight = func() error { return nil }
			newConfig = config.New
			ensureVM = func(name string, cfg config.Config, projectDir string) error {
				t.Fatal("ensureVM must not run for a shared-bound compose subcommand (G-12-2)")
				return nil
			}
			composeUp = func(vmName string, cfg config.Config, projectDir, vmRelComposeFile string, noSync bool) error {
				t.Fatal("composeUp must not run for a shared-bound project")
				return nil
			}
			composeDown = func(vmName string, cfg config.Config, projectDir, vmRelComposeFile string, dropVolumes bool) error {
				t.Fatal("composeDown must not run for a shared-bound project")
				return nil
			}
			composeLogs = func(vmName string, cfg config.Config, vmRelComposeFile, service string, follow bool, tail int) error {
				t.Fatal("composeLogs must not run for a shared-bound project")
				return nil
			}
			composePs = func(vmName string, cfg config.Config, vmRelComposeFile string) error {
				t.Fatal("composePs must not run for a shared-bound project")
				return nil
			}
			composeRestart = func(vmName string, cfg config.Config, vmRelComposeFile, service string) error {
				t.Fatal("composeRestart must not run for a shared-bound project")
				return nil
			}

			_, err = execRoot(t, argv)
			require.Error(t, err, "a shared-bound project must refuse compose %s", label)
			require.Contains(t, err.Error(), vm.SharedVMName, "the refusal must name the shared VM")
		})
	}
}

func TestCompose_PerProjectBindingReachesSeam(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origPs, origResolve := checkPreflight, newConfig, ensureVM, composePs, composeResolveFile
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVM, composePs, composeResolveFile = origPreflight, origNewConfig, origEnsure, origPs, origResolve
		composeFileFlag = ""
	})

	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	t.Chdir(tmp)

	require.NoError(t, os.WriteFile(filepath.Join(tmp, "compose.yml"), []byte("services:\n  api:\n    image: nginx\n"), 0o644))

	cwd, err := os.Getwd()
	require.NoError(t, err)
	name, err := naming.NameWithPostfix(cwd)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)
	require.NoError(t, config.WriteBinding(cfg, config.Binding{VM: name, Mode: config.BindingModePerProject}))

	checkPreflight = func() error { return nil }
	newConfig = config.New
	ensureVM = func(name string, cfg config.Config, projectDir string) error { return nil }

	var reached bool
	composePs = func(vmName string, cfg config.Config, vmRelComposeFile string) error {
		reached = true
		return nil
	}

	_, err = execRoot(t, []string{"compose", "ps", "--file", "compose.yml"})
	require.NoError(t, err)
	require.True(t, reached, "a per-project-bound project must reach the composePs seam — only shared bindings are refused")
}
