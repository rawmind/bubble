package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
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

func TestComposeCmd_HelpMatchesShortF(t *testing.T) {
	out, err := execRoot(t, []string{"compose", "--help"})
	require.NoError(t, err)
	require.Contains(t, out, composeCmd.Long)

	require.Contains(t, composeCmd.Long, `-f is the compose file for "up" and "down", but means follow for "logs"`)
	require.Equal(t, "file", composeUpCmd.Flags().ShorthandLookup("f").Name)
	require.Equal(t, "file", composeDownCmd.Flags().ShorthandLookup("f").Name)
	require.Equal(t, "follow", composeLogsCmd.Flags().ShorthandLookup("f").Name)
	for _, cmd := range []*cobra.Command{composePsCmd, composeRestartCmd} {
		require.Nil(t, cmd.Flags().ShorthandLookup("f"), "%s must not give -f a meaning the help leaves out", cmd.Name())
	}
}

func TestComposeUp_UnknownFlagRejected(t *testing.T) {
	_, err := execRoot(t, []string{"compose", "up", "--nope"})
	require.Error(t, err, "an unknown flag must be rejected by cobra — no passthrough")
}

func TestComposeDown_UnknownFlagRejected(t *testing.T) {
	_, err := execRoot(t, []string{"compose", "down", "--nope"})
	require.Error(t, err, "an unknown flag must be rejected by cobra — no passthrough")
}

func TestComposeDown_VolumesFlagThreaded(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origDown, origResolve := checkPreflight, newConfig, ensureVMObserving, composeDown, composeResolveFile
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVMObserving, composeDown, composeResolveFile = origPreflight, origNewConfig, origEnsure, origDown, origResolve
		composeFileFlag = ""
		composeDownVolumes = false
	})

	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	t.Chdir(tmp)

	require.NoError(t, os.WriteFile(filepath.Join(tmp, "compose.yml"), []byte("services:\n  api:\n    image: nginx\n"), 0o644))

	checkPreflight = func() error { return nil }
	newConfig = config.New
	ensureVMObserving = func(name string, cfg config.Config) error { return nil }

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
	require.Error(t, err, "an unknown flag must be rejected by cobra — no passthrough")
}

func TestComposeLogs_ExcessPositionalRejected(t *testing.T) {
	_, err := execRoot(t, []string{"compose", "logs", "a", "b"})
	require.Error(t, err, "logs takes at most one service positional (MaximumNArgs(1))")
}

func TestComposeLogs_FollowTailServiceThreaded(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origLogs, origResolve := checkPreflight, newConfig, ensureVMObserving, composeLogs, composeResolveFile
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVMObserving, composeLogs, composeResolveFile = origPreflight, origNewConfig, origEnsure, origLogs, origResolve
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
	ensureVMObserving = func(name string, cfg config.Config) error { return nil }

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
	origPreflight, origNewConfig, origEnsure, origLogs, origResolve := checkPreflight, newConfig, ensureVMObserving, composeLogs, composeResolveFile
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVMObserving, composeLogs, composeResolveFile = origPreflight, origNewConfig, origEnsure, origLogs, origResolve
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
	ensureVMObserving = func(name string, cfg config.Config) error { return nil }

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
	require.Error(t, err, "ps exposes no flags beyond --file — unknown flags rejected")
}

func TestComposeRestart_ExcessPositionalRejected(t *testing.T) {
	_, err := execRoot(t, []string{"compose", "restart", "a", "b"})
	require.Error(t, err, "restart takes at most one service positional (MaximumNArgs(1))")
}

func TestComposeRestart_ServiceThreaded(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origRestart, origResolve := checkPreflight, newConfig, ensureVMObserving, composeRestart, composeResolveFile
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVMObserving, composeRestart, composeResolveFile = origPreflight, origNewConfig, origEnsure, origRestart, origResolve
		composeFileFlag = ""
	})

	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	t.Chdir(tmp)

	require.NoError(t, os.WriteFile(filepath.Join(tmp, "compose.yml"), []byte("services:\n  api:\n    image: nginx\n"), 0o644))

	checkPreflight = func() error { return nil }
	newConfig = config.New
	ensureVMObserving = func(name string, cfg config.Config) error { return nil }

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
	origPreflight, origNewConfig, origEnsure, origRestart, origResolve := checkPreflight, newConfig, ensureVMObserving, composeRestart, composeResolveFile
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVMObserving, composeRestart, composeResolveFile = origPreflight, origNewConfig, origEnsure, origRestart, origResolve
		composeFileFlag = ""
	})

	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	t.Chdir(tmp)

	require.NoError(t, os.WriteFile(filepath.Join(tmp, "compose.yaml"), []byte("services:\n  api:\n    image: nginx\n"), 0o644))

	checkPreflight = func() error { return nil }
	newConfig = config.New
	ensureVMObserving = func(name string, cfg config.Config) error { return nil }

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
	origPreflight, origNewConfig, origEnsure, origPs, origResolve := checkPreflight, newConfig, ensureVMObserving, composePs, composeResolveFile
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVMObserving, composePs, composeResolveFile = origPreflight, origNewConfig, origEnsure, origPs, origResolve
		composeFileFlag = ""
	})

	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	t.Chdir(tmp)

	require.NoError(t, os.WriteFile(filepath.Join(tmp, "compose.yml"), []byte("services:\n  api:\n    image: nginx\n"), 0o644))

	checkPreflight = func() error { return nil }
	newConfig = config.New
	ensureVMObserving = func(name string, cfg config.Config) error { return nil }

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
	origPreflight, origNewConfig, origEnsure, origUp := checkPreflight, newConfig, ensureVMObserving, composeUp
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVMObserving, composeUp = origPreflight, origNewConfig, origEnsure, origUp
		composeFileFlag = ""
	})

	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	t.Chdir(tmp)

	require.NoError(t, os.WriteFile(filepath.Join(tmp, "compose.yml"), []byte("services:\n  api:\n    image: nginx\n"), 0o644))

	checkPreflight = func() error { return nil }
	newConfig = config.New
	ensureVMObserving = func(name string, cfg config.Config) error { return nil }

	var capturedRel string
	composeUp = func(vmName string, cfg config.Config, projectDir, vmRelComposeFile string, services []string) error {
		capturedRel = vmRelComposeFile
		return nil
	}

	_, err := execRoot(t, []string{"compose", "up", "--file", "compose.yml"})
	require.NoError(t, err)
	require.Equal(t, "compose.yml", capturedRel, "the explicit -f file must be threaded through as the VM-relative compose file")
}

func TestComposeUp_ServicesThreadedAndArityAccepted(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origUp, origValidate := checkPreflight, newConfig, ensureVMObserving, composeUp, composeValidateServices
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVMObserving, composeUp, composeValidateServices = origPreflight, origNewConfig, origEnsure, origUp, origValidate
		composeFileFlag = ""
	})

	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	t.Chdir(tmp)

	require.NoError(t, os.WriteFile(filepath.Join(tmp, "compose.yml"), []byte("services:\n  web:\n    image: nginx\n  api:\n    image: nginx\n"), 0o644))

	checkPreflight = func() error { return nil }
	newConfig = config.New
	ensureVMObserving = func(name string, cfg config.Config) error { return nil }
	composeValidateServices = func(composeFilePath string, requested []string) error { return nil }

	var capturedServices []string
	composeUp = func(vmName string, cfg config.Config, projectDir, vmRelComposeFile string, services []string) error {
		capturedServices = services
		return nil
	}

	_, err := execRoot(t, []string{"compose", "up", "--file", "compose.yml", "web", "api"})
	require.NoError(t, err, "compose up with trailing service positionals must not be arity-rejected")
	require.Equal(t, []string{"web", "api"}, capturedServices, "the trailing service names must thread through to the composeUp seam")
}

func TestComposeUp_NoServicesThreadsEmpty(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origUp, origValidate := checkPreflight, newConfig, ensureVMObserving, composeUp, composeValidateServices
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVMObserving, composeUp, composeValidateServices = origPreflight, origNewConfig, origEnsure, origUp, origValidate
		composeFileFlag = ""
	})

	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	t.Chdir(tmp)

	require.NoError(t, os.WriteFile(filepath.Join(tmp, "compose.yaml"), []byte("services:\n  api:\n    image: nginx\n"), 0o644))

	checkPreflight = func() error { return nil }
	newConfig = config.New
	ensureVMObserving = func(name string, cfg config.Config) error { return nil }
	composeValidateServices = func(composeFilePath string, requested []string) error { return nil }

	var capturedServices []string
	composeUp = func(vmName string, cfg config.Config, projectDir, vmRelComposeFile string, services []string) error {
		capturedServices = services
		return nil
	}

	_, err := execRoot(t, []string{"compose", "up"})
	require.NoError(t, err)
	require.Empty(t, capturedServices, "no-arg compose up must thread an empty service set so the full stack starts (backward-compat)")
}

func TestComposeUp_UnknownServiceSkipsAllVMWork(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origUp, origValidate := checkPreflight, newConfig, ensureVMObserving, composeUp, composeValidateServices
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVMObserving, composeUp, composeValidateServices = origPreflight, origNewConfig, origEnsure, origUp, origValidate
		composeFileFlag = ""
	})

	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	t.Chdir(tmp)

	require.NoError(t, os.WriteFile(filepath.Join(tmp, "compose.yaml"), []byte("services:\n  api:\n    image: nginx\n"), 0o644))

	checkPreflight = func() error { return nil }
	newConfig = config.New
	composeValidateServices = func(composeFilePath string, requested []string) error {
		return fmt.Errorf("bubble: error: no such service nope (available: api)")
	}
	ensureVMObserving = func(name string, cfg config.Config) error {
		t.Fatal("ensureVMObserving must not be called when a service name fails validation")
		return nil
	}
	composeUp = func(vmName string, cfg config.Config, projectDir, vmRelComposeFile string, services []string) error {
		t.Fatal("composeUp must not be called when a service name fails validation")
		return nil
	}

	_, err := execRoot(t, []string{"compose", "up", "nope"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "no such service nope", "an unknown service name must fail fast before any VM work")
}

func TestComposeUp_FailingPreflightSkipsAllVMWork(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origUp := checkPreflight, newConfig, ensureVMObserving, composeUp
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVMObserving, composeUp = origPreflight, origNewConfig, origEnsure, origUp
		composeFileFlag = ""
	})

	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	t.Chdir(tmp)

	require.NoError(t, os.WriteFile(filepath.Join(tmp, "compose.yaml"), []byte("services:\n  api:\n    build: .\n"), 0o644))

	checkPreflight = func() error { return nil }
	newConfig = config.New
	ensureVMObserving = func(name string, cfg config.Config) error {
		t.Fatal("ensureVMObserving must not be called when the compose preflight fails")
		return nil
	}
	composeUp = func(vmName string, cfg config.Config, projectDir, vmRelComposeFile string, services []string) error {
		t.Fatal("composeUp must not be called when the compose preflight fails")
		return nil
	}

	_, err := execRoot(t, []string{"compose", "up"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "uses build:", "a build: offender must surface host-side before any VM work")
}

func TestCompose_SharedBindingRoutesEverySubcommand(t *testing.T) {
	subcommands := map[string][]string{
		"up":      {"compose", "up", "--file", "compose.yml"},
		"down":    {"compose", "down", "--file", "compose.yml"},
		"logs":    {"compose", "logs", "--file", "compose.yml"},
		"ps":      {"compose", "ps", "--file", "compose.yml"},
		"restart": {"compose", "restart", "--file", "compose.yml"},
	}

	for label, argv := range subcommands {
		t.Run(label+" routes a shared-bound project to the shared VM", func(t *testing.T) {
			origPreflight, origNewConfig, origEnsure, origResolve := checkPreflight, newConfig, ensureVMObserving, composeResolveFile
			origUp, origDown, origLogs, origPs, origRestart := composeUp, composeDown, composeLogs, composePs, composeRestart
			t.Cleanup(func() {
				checkPreflight, newConfig, ensureVMObserving, composeResolveFile = origPreflight, origNewConfig, origEnsure, origResolve
				composeUp, composeDown, composeLogs, composePs, composeRestart = origUp, origDown, origLogs, origPs, origRestart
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
			require.NoError(t, config.WriteBinding(cfg, config.Binding{VM: vm.SharedVMName, Mode: config.BindingModeShared}))

			checkPreflight = func() error { return nil }
			newConfig = config.New

			var ensureVMName, seamVMName string
			ensureVMObserving = func(name string, cfg config.Config) error {
				ensureVMName = name
				return nil
			}
			composeUp = func(vmName string, cfg config.Config, projectDir, vmRelComposeFile string, services []string) error {
				seamVMName = vmName
				return nil
			}
			composeDown = func(vmName string, cfg config.Config, projectDir, vmRelComposeFile string, dropVolumes bool) error {
				seamVMName = vmName
				return nil
			}
			composeLogs = func(vmName string, cfg config.Config, vmRelComposeFile, service string, follow bool, tail int) error {
				seamVMName = vmName
				return nil
			}
			composePs = func(vmName string, cfg config.Config, vmRelComposeFile string) error {
				seamVMName = vmName
				return nil
			}
			composeRestart = func(vmName string, cfg config.Config, vmRelComposeFile, service string) error {
				seamVMName = vmName
				return nil
			}

			_, err = execRoot(t, argv)
			require.NoError(t, err, "a shared-bound project must run compose %s with no refusal", label)
			require.Equal(t, vm.SharedVMName, seamVMName, "compose %s must dispatch to the shared VM", label)
			require.Equal(t, vm.SharedVMName, ensureVMName, "compose %s must ensure the shared VM", label)
		})
	}
}

func TestCompose_PerProjectBindingReachesSeam(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origPs, origResolve := checkPreflight, newConfig, ensureVMObserving, composePs, composeResolveFile
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVMObserving, composePs, composeResolveFile = origPreflight, origNewConfig, origEnsure, origPs, origResolve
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

	var ensureVMName string
	ensureVMObserving = func(name string, cfg config.Config) error {
		ensureVMName = name
		return nil
	}

	var reached bool
	var seamVMName string
	composePs = func(vmName string, cfg config.Config, vmRelComposeFile string) error {
		reached = true
		seamVMName = vmName
		return nil
	}

	_, err = execRoot(t, []string{"compose", "ps", "--file", "compose.yml"})
	require.NoError(t, err)
	require.True(t, reached, "a per-project-bound project must reach the composePs seam")
	require.Equal(t, name, seamVMName, "a per-project-bound project must dispatch to its per-project VM name, not the shared VM")
	require.Equal(t, name, ensureVMName, "a per-project-bound project must ensure its per-project VM")
}
