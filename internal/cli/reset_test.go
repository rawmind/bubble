package cli

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/naming"
	"bubble/internal/vm"
)

type refusingReader struct{ t *testing.T }

func (r refusingReader) Read(p []byte) (int, error) {
	r.t.Fatal("--force must reset without ever reading the confirmation prompt's input")
	return 0, io.EOF
}

func stubResetSeams(t *testing.T) {
	t.Helper()
	origPreflight, origNewConfig, origReset, origEnsure, origTerm :=
		checkPreflight, newConfig, resetWorkspace, ensureExistingSandbox, stdinIsTerminal
	t.Cleanup(func() {
		checkPreflight, newConfig, resetWorkspace, ensureExistingSandbox, stdinIsTerminal =
			origPreflight, origNewConfig, origReset, origEnsure, origTerm
		resetForce = false
	})

	checkPreflight = func() error { return nil }
	newConfig = config.New
	ensureExistingSandbox = func(name string, cfg config.Config) error { return nil }
	stdinIsTerminal = func() bool {
		t.Fatal("the terminal seam must not be consulted on a path that never prompts")
		return false
	}
	resetWorkspace = func(vmName string, cfg config.Config, projectDir string, confirmed bool) error {
		t.Fatalf("unexpected resetWorkspace call (vm=%s confirmed=%v)", vmName, confirmed)
		return nil
	}
}

func stubResetStdin(t *testing.T, input string) {
	t.Helper()
	rootCmd.SetIn(strings.NewReader(input))
	t.Cleanup(func() { rootCmd.SetIn(nil) })
}

func TestResetCmd_RegisteredOnRoot(t *testing.T) {
	var found bool
	for _, c := range rootCmd.Commands() {
		if c.Name() == "reset" {
			found = true
		}
	}
	require.True(t, found, "`bubble reset` must be registered on the root command")
}

func TestResetCmd_ForceSkipsPrompt(t *testing.T) {
	for _, spelling := range []string{"--force", "-y"} {
		t.Run(spelling, func(t *testing.T) {
			stubResetSeams(t)
			t.Setenv("HOME", t.TempDir())

			var calls int
			var gotConfirmed bool
			resetWorkspace = func(vmName string, cfg config.Config, projectDir string, confirmed bool) error {
				calls++
				gotConfirmed = confirmed
				return nil
			}

			_, err := execRoot(t, []string{"reset", spelling})
			require.NoError(t, err)
			require.Equal(t, 1, calls, "%s must reset in a single call with no prompt", spelling)
			require.True(t, gotConfirmed, "%s must pass confirmed=true straight through", spelling)
		})
	}
}

func TestResetCmd_ForceNeverReachesPrompt(t *testing.T) {
	stubResetSeams(t)
	t.Setenv("HOME", t.TempDir())

	rootCmd.SetIn(refusingReader{t})
	t.Cleanup(func() { rootCmd.SetIn(nil) })

	var calls int
	var gotConfirmed bool
	resetWorkspace = func(vmName string, cfg config.Config, projectDir string, confirmed bool) error {
		calls++
		gotConfirmed = confirmed
		return vm.ErrResetNeedsConfirmation
	}

	_, err := execRoot(t, []string{"reset", "--force"})
	require.Error(t, err)
	require.ErrorIs(t, err, vm.ErrResetNeedsConfirmation,
		"the forced path must surface whatever the reset returned rather than re-entering the prompt")
	require.Equal(t, 1, calls, "--force must reach the reset seam exactly once")
	require.True(t, gotConfirmed)
}

func TestResetCmd_PromptYesProceeds(t *testing.T) {
	stubResetSeams(t)
	t.Setenv("HOME", t.TempDir())
	stubResetStdin(t, "y\n")

	stdinIsTerminal = func() bool { return true }

	var confirmations []bool
	resetWorkspace = func(vmName string, cfg config.Config, projectDir string, confirmed bool) error {
		confirmations = append(confirmations, confirmed)
		if !confirmed {
			return vm.ErrResetNeedsConfirmation
		}
		return nil
	}

	out, err := execRoot(t, []string{"reset"})
	require.NoError(t, err)
	require.Equal(t, []bool{false, true}, confirmations,
		"a yes answer must re-invoke the reset confirmed, which re-runs the live-session guard after the human answered")
	require.Contains(t, out, "bubble export", "the prompt must name the escape hatch")
}

func TestResetCmd_PromptNoAborts(t *testing.T) {
	stubResetSeams(t)
	t.Setenv("HOME", t.TempDir())
	stubResetStdin(t, "n\n")

	stdinIsTerminal = func() bool { return true }

	var calls int
	resetWorkspace = func(vmName string, cfg config.Config, projectDir string, confirmed bool) error {
		calls++
		if confirmed {
			t.Fatal("a declined confirmation must never reach a confirmed reset")
		}
		return vm.ErrResetNeedsConfirmation
	}

	out, err := execRoot(t, []string{"reset"})
	require.NoError(t, err, "an aborted confirmation is not an error")
	require.Equal(t, 1, calls)
	require.Contains(t, out, "aborted")
}

func TestResetCmd_NonTTYRefuses(t *testing.T) {
	stubResetSeams(t)
	t.Setenv("HOME", t.TempDir())

	stdinIsTerminal = func() bool { return false }

	var calls int
	resetWorkspace = func(vmName string, cfg config.Config, projectDir string, confirmed bool) error {
		calls++
		if confirmed {
			t.Fatal("without a terminal to confirm on, reset must refuse rather than destroy")
		}
		return vm.ErrResetNeedsConfirmation
	}

	_, err := execRoot(t, []string{"reset"})
	require.Error(t, err)
	require.Equal(t, 1, calls, "the second, confirmed reset invocation must never happen")
	require.Contains(t, err.Error(), "--force")
	require.Contains(t, err.Error(), "-y")
}

func TestResetCmd_SharedBindingSelectsSharedVM(t *testing.T) {
	stubResetSeams(t)
	t.Setenv("HOME", t.TempDir())

	name, err := currentProjectName(t)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)
	require.NoError(t, config.WriteBinding(cfg, config.Binding{VM: vm.SharedVMName, Mode: config.BindingModeShared}))

	var ensuredName string
	ensureExistingSandbox = func(name string, cfg config.Config) error {
		ensuredName = name
		return nil
	}

	var resetVMName, resetCfgName string
	resetWorkspace = func(vmName string, cfg config.Config, projectDir string, confirmed bool) error {
		resetVMName = vmName
		resetCfgName = cfg.Name
		return nil
	}

	_, err = execRoot(t, []string{"reset", "--force"})
	require.NoError(t, err)
	require.Equal(t, vm.SharedVMName, resetVMName, "a shared-bound project must reset against the shared VM")
	require.Equal(t, vm.SharedVMName, ensuredName, "the existence check must target the same VM the reset does")
	require.Equal(t, name, resetCfgName, "cfg stays project-keyed so the destination is the project subdirectory")
}

func TestResetCmd_MissingSandboxRefusesWithoutResetting(t *testing.T) {
	stubResetSeams(t)
	t.Setenv("HOME", t.TempDir())

	sentinel := errors.New("bubble: error: no sandbox found for this project — run `bubble shell` first")
	ensureExistingSandbox = func(name string, cfg config.Config) error { return sentinel }

	_, err := execRoot(t, []string{"reset", "--force"})
	require.Error(t, err)
	require.ErrorIs(t, err, sentinel, "a project with no sandbox must surface the no-auto-create error, not be bootstrapped")
}

func TestResetCmd_LongHelpNamesEveryRefusal(t *testing.T) {
	long := resetCmd.Long

	for _, want := range []struct{ condition, remedy string }{
		{"live bubble session", "exit"},
		{"compose stack", "bubble compose down"},
		{"export", "finish"},
	} {
		require.Contains(t, long, want.condition,
			"the long help must name every condition that blocks a reset")
		require.Contains(t, long, want.remedy,
			"each blocking condition must state its own remedy: %s", want.condition)
	}
}

func TestResetCmd_HasNoSharedFlag(t *testing.T) {
	require.Nil(t, resetCmd.Flags().Lookup("shared"),
		"reset must select its VM from the binding alone; a --shared flag could disagree with the binding")
}

func TestResetCmd_ForceFlagCarriesShorthandY(t *testing.T) {
	force := resetCmd.Flags().Lookup("force")
	require.NotNil(t, force)
	require.Equal(t, "y", force.Shorthand, "--force and -y must be one flag with one source of truth")
	require.Same(t, force, resetCmd.Flags().ShorthandLookup("y"))
}

func currentProjectName(t *testing.T) (string, error) {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return naming.NameWithPostfix(cwd)
}

func TestResetCmd_RepoAsksBeforeDroppingAWritableRepo(t *testing.T) {
	stubResetSeams(t)
	t.Setenv("HOME", t.TempDir())
	origRepo := resetRepo
	t.Cleanup(func() { resetRepo = origRepo; resetRepoFlag = "" })
	stdinIsTerminal = func() bool { return true }

	var confirmations []bool
	resetRepo = func(vmName string, cfg config.Config, name string, confirmed bool) error {
		require.Equal(t, "lib", name)
		confirmations = append(confirmations, confirmed)
		if !confirmed {
			return vm.ErrResetNeedsConfirmation
		}
		return nil
	}

	stubResetStdin(t, "n\n")
	_, err := execRoot(t, []string{"reset", "--repo", "lib"})
	require.NoError(t, err)
	require.Equal(t, []bool{false}, confirmations, "answering no must leave the repo alone")

	confirmations = nil
	stubResetStdin(t, "y\n")
	_, err = execRoot(t, []string{"reset", "--repo", "lib"})
	require.NoError(t, err)
	require.Equal(t, []bool{false, true}, confirmations)
}
