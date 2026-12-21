package cli

import (
	"errors"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/naming"
	"bubble/internal/subprocess"
	"bubble/internal/vm"
)

type runCall struct {
	vmName  string
	cfgName string
	network string
	command []string
	mode    vm.WorkspaceMode
}

func stubRunCmd(t *testing.T) *[]runCall {
	t.Helper()
	origPreflight, origNewConfig, origEnsure, origRun, origExists := checkPreflight, newConfig, ensureVM, runVMCommand, perProjectVMExists
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVM, runVMCommand, perProjectVMExists = origPreflight, origNewConfig, origEnsure, origRun, origExists
		dockerfileFlag = ""
		presetFlag = nil
		sharedFlag = false
		networkFlag = ""
		noSyncFlag = false
		syncFlag = false
		for _, name := range []string{"sync", "no-sync"} {
			runCmd.Flags().Lookup(name).Changed = false
		}
	})

	t.Setenv("HOME", t.TempDir())
	checkPreflight = func() error { return nil }
	newConfig = config.New
	perProjectVMExists = func(name string) (bool, error) { return false, nil }
	ensureVM = func(name string, cfg config.Config, projectDir string) error { return nil }

	calls := &[]runCall{}
	runVMCommand = func(vmName string, cfg config.Config, projectDir string, networkName string, command []string, mode vm.WorkspaceMode) error {
		*calls = append(*calls, runCall{vmName: vmName, cfgName: cfg.Name, network: networkName, command: command, mode: mode})
		return nil
	}
	return calls
}

func TestRunCmd_PassesCommandAfterDoubleDashVerbatim(t *testing.T) {
	calls := stubRunCmd(t)

	_, err := execRoot(t, []string{"run", "--", "claude", "-p", "do .handoff/TASK.md", "--dangerously-skip-permissions"})
	require.NoError(t, err)

	cwd, err := os.Getwd()
	require.NoError(t, err)
	expectedName, err := naming.NameWithPostfix(cwd)
	require.NoError(t, err)

	require.Len(t, *calls, 1)
	require.Equal(t, expectedName, (*calls)[0].vmName)
	require.Equal(t, []string{"claude", "-p", "do .handoff/TASK.md", "--dangerously-skip-permissions"}, (*calls)[0].command)
	require.Equal(t, vm.WorkspaceResume, (*calls)[0].mode, "run must not discard sandbox work unless asked")
}

func TestRunCmd_FlagsAfterTheCommandBelongToTheCommand(t *testing.T) {
	calls := stubRunCmd(t)

	_, err := execRoot(t, []string{"run", "--no-sync", "git", "status", "--short", "--no-sync"})
	require.NoError(t, err)

	require.Len(t, *calls, 1)
	require.Equal(t, []string{"git", "status", "--short", "--no-sync"}, (*calls)[0].command)
	require.Equal(t, vm.WorkspaceNoSync, (*calls)[0].mode)
}

func TestRunCmd_SyncFlagAsksForAFreshCopy(t *testing.T) {
	calls := stubRunCmd(t)

	_, err := execRoot(t, []string{"run", "--sync", "--", "true"})
	require.NoError(t, err)
	require.Len(t, *calls, 1)
	require.Equal(t, vm.WorkspaceSync, (*calls)[0].mode)
}

func TestRunCmd_SyncAndNoSyncConflict(t *testing.T) {
	calls := stubRunCmd(t)

	_, err := execRoot(t, []string{"run", "--sync", "--no-sync", "--", "true"})
	require.Error(t, err)
	require.Empty(t, *calls)
}

func TestRunCmd_RequiresACommand(t *testing.T) {
	calls := stubRunCmd(t)

	_, err := execRoot(t, []string{"run"})
	require.Error(t, err)
	require.Empty(t, *calls)
}

func TestRunCmd_PropagatesExitCode(t *testing.T) {
	stubRunCmd(t)
	runVMCommand = func(vmName string, cfg config.Config, projectDir string, networkName string, command []string, mode vm.WorkspaceMode) error {
		return &subprocess.SilentExitError{Code: 4}
	}

	_, err := execRoot(t, []string{"run", "--", "false"})
	var silentErr *subprocess.SilentExitError
	require.True(t, errors.As(err, &silentErr))
	require.Equal(t, 4, silentErr.Code)
}

func TestRunCmd_SharedBindingIsRecordedEvenWhenTheCommandFails(t *testing.T) {
	stubRunCmd(t)

	cwd, err := os.Getwd()
	require.NoError(t, err)
	expectedName, err := naming.NameWithPostfix(cwd)
	require.NoError(t, err)
	cfg, err := config.New(expectedName)
	require.NoError(t, err)

	runVMCommand = func(vmName string, c config.Config, projectDir string, networkName string, command []string, mode vm.WorkspaceMode) error {
		require.Equal(t, "bubble-shared", vmName)
		_, bound, err := config.ReadBinding(cfg)
		require.NoError(t, err)
		require.True(t, bound, "the binding must exist before the command runs, so a later export finds the shared VM")
		return &subprocess.SilentExitError{Code: 1}
	}

	_, err = execRoot(t, []string{"run", "--shared", "--", "false"})
	require.Error(t, err)

	b, ok, err := config.ReadBinding(cfg)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, config.BindingModeShared, b.Mode)
}

func TestRunCmd_ListedInRootHelp(t *testing.T) {
	out, err := execRoot(t, []string{"--help"})
	require.NoError(t, err)
	require.Contains(t, out, runCmd.Short)
}

func TestLegacyMountWarning_ShellOnly(t *testing.T) {
	stubRunCmd(t)
	origEnter, origWarn := enterVMShell, warnLegacyMount
	t.Cleanup(func() { enterVMShell, warnLegacyMount = origEnter, origWarn })
	enterVMShell = func(name string, cfg config.Config, projectDir string, networkName string) error { return nil }

	var warnedFor []string
	warnLegacyMount = func(name string, cfg config.Config) { warnedFor = append(warnedFor, name) }

	_, err := execRoot(t, []string{"run", "--", "true"})
	require.NoError(t, err)
	require.Empty(t, warnedFor, "run is scripted; its stderr must not carry the legacy-mount warning")

	_, err = execRoot(t, []string{"shell"})
	require.NoError(t, err)
	require.Len(t, warnedFor, 1, "the interactive shell is where the warning belongs")
}
