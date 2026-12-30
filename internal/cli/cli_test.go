package cli

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/export"
	"bubble/internal/naming"
	"bubble/internal/network"
	"bubble/internal/preset"
	"bubble/internal/vm"
)

var sandboxNameRe = regexp.MustCompile(`bubble-[a-z0-9-]+-[0-9a-f]{16}`)

func execRoot(t *testing.T, args []string) (string, error) {
	t.Helper()

	buf := &bytes.Buffer{}
	rootCmd.SetOut(buf)
	rootCmd.SetErr(buf)
	rootCmd.SetArgs(args)
	t.Cleanup(func() {
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
		rootCmd.SetArgs(nil)
		resetHelpFlag(rootCmd)
	})

	err := rootCmd.Execute()
	resetHelpFlag(rootCmd)
	return buf.String(), err
}

func resetHelpFlag(cmd *cobra.Command) {
	if f := cmd.Flags().Lookup("help"); f != nil {
		_ = f.Value.Set("false")
		f.Changed = false
	}
	for _, c := range cmd.Commands() {
		resetHelpFlag(c)
	}
}

func TestRootCmd_BareInvocationAndHelpAreIdentical(t *testing.T) {
	bareOut, bareErr := execRoot(t, nil)
	require.NoError(t, bareErr)

	helpOut, helpErr := execRoot(t, []string{"--help"})
	require.NoError(t, helpErr)

	require.Equal(t, bareOut, helpOut, "bare `bubble` and `bubble --help` must print identical output")

	require.Contains(t, bareOut, rootCmd.Long)
	require.Contains(t, bareOut, shellCmd.Short, "root help must list the shell subcommand (via its Short text in Available Commands)")
	require.Contains(t, bareOut, exportCmd.Short, "root help must list the export subcommand (via its Short text in Available Commands)")
}

func TestShellHelp_DistinctFromRoot(t *testing.T) {
	out, err := execRoot(t, []string{"shell", "--help"})
	require.NoError(t, err)

	require.Contains(t, out, shellCmd.Long)
	require.NotContains(t, out, rootCmd.Long, "shell --help must not echo root's Long description")
}

func TestShellCmd_RealExecution_EnsurePathCompletes(t *testing.T) {
	origEnter := enterVMShell
	t.Cleanup(func() { enterVMShell = origEnter })
	enterVMShell = func(name string, cfg config.Config, projectDir string, networkName string) error { return nil }

	if os.Getenv("BUBBLE_TEST_REAL_VM") == "" {
		t.Skip("set BUBBLE_TEST_REAL_VM=1 to run this test — bubble shell now provisions a real Lima VM via vm.Ensure, which is unsuitable for routine `go test ./...` runs")
	}
	if _, err := exec.LookPath("limactl"); err != nil {
		t.Skip("limactl not found on PATH; skipping real integration test")
	}

	_, err := execRoot(t, []string{"shell"})
	require.NoError(t, err)
}

func TestShellCmd_InvokesInteractiveEntryAfterEnsure(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origEnter := checkPreflight, newConfig, ensureVM, enterVMShell
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVM, enterVMShell = origPreflight, origNewConfig, origEnsure, origEnter
	})

	t.Setenv("HOME", t.TempDir())

	checkPreflight = func() error { return nil }
	newConfig = config.New

	var ensuredName string
	var enteredName string
	ensureVM = func(name string, cfg config.Config) error {
		ensuredName = name
		return nil
	}
	enterVMShell = func(name string, cfg config.Config, projectDir string, networkName string) error {
		enteredName = name
		return nil
	}

	_, err := execRoot(t, []string{"shell"})
	require.NoError(t, err)

	cwd, err := os.Getwd()
	require.NoError(t, err)
	expectedName, err := naming.NameWithPostfix(cwd)
	require.NoError(t, err)

	require.Equal(t, expectedName, ensuredName)
	require.Equal(t, expectedName, enteredName)
}

func TestShellCmd_PropagatesInteractiveEntryError(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origEnter := checkPreflight, newConfig, ensureVM, enterVMShell
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVM, enterVMShell = origPreflight, origNewConfig, origEnsure, origEnter
	})

	t.Setenv("HOME", t.TempDir())

	checkPreflight = func() error { return nil }
	newConfig = config.New
	ensureVM = func(name string, cfg config.Config) error { return nil }
	enterVMShell = func(name string, cfg config.Config, projectDir string, networkName string) error {
		return errors.New("attach failed")
	}

	_, err := execRoot(t, []string{"shell"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "attach failed")
}

func resetShellFlags(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		dockerfileFlag = ""
		presetFlag = nil
	})
}

func TestShellCmd_PresetResolvesBeforeEnsure(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origEnter := checkPreflight, newConfig, ensureVM, enterVMShell
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVM, enterVMShell = origPreflight, origNewConfig, origEnsure, origEnter
	})
	resetShellFlags(t)

	t.Setenv("HOME", t.TempDir())

	checkPreflight = func() error { return nil }
	newConfig = config.New
	ensureVM = func(name string, cfg config.Config) error {
		t.Fatal("ensureVM must not be called when the --preset selection is invalid")
		return nil
	}
	enterVMShell = func(name string, cfg config.Config, projectDir string, networkName string) error { return nil }

	_, err := execRoot(t, []string{"shell", "--preset", "definitely-not-a-preset"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "unknown preset")
	require.Contains(t, err.Error(), "claude-code", "the error must name the available built-ins")
}

func TestShellCmd_PresetSelectionReachesConfigInOrder(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origEnter, origResolve := checkPreflight, newConfig, ensureVM, enterVMShell, resolvePresets
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVM, enterVMShell, resolvePresets = origPreflight, origNewConfig, origEnsure, origEnter, origResolve
	})
	resetShellFlags(t)

	t.Setenv("HOME", t.TempDir())

	checkPreflight = func() error { return nil }
	newConfig = config.New

	var resolverSaw []string
	resolvePresets = func(cwd string, args []string) ([]preset.Preset, error) {
		resolverSaw = append([]string(nil), args...)
		out := make([]preset.Preset, 0, len(args))
		for _, a := range args {
			out = append(out, preset.New(a, nil, nil, "echo "+a, "", a, []byte("name: "+a+"\n")))
		}
		return out, nil
	}

	var captured []preset.Preset
	ensureVM = func(name string, cfg config.Config) error {
		captured = cfg.Presets
		return nil
	}
	enterVMShell = func(name string, cfg config.Config, projectDir string, networkName string) error { return nil }

	_, err := execRoot(t, []string{"shell", "--preset", "beta", "--preset", "alpha"})
	require.NoError(t, err)

	require.Equal(t, []string{"beta", "alpha"}, resolverSaw,
		"--preset must not comma-split and must preserve CLI order")
	require.Len(t, captured, 2)
	require.Equal(t, "beta", captured[0].Name, "selection order is layer order, not sorted order")
	require.Equal(t, "alpha", captured[1].Name)
}

func TestShellCmd_NoPresetLeavesSelectionEmpty(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origEnter := checkPreflight, newConfig, ensureVM, enterVMShell
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVM, enterVMShell = origPreflight, origNewConfig, origEnsure, origEnter
	})
	resetShellFlags(t)

	t.Setenv("HOME", t.TempDir())

	checkPreflight = func() error { return nil }
	newConfig = config.New

	var captured []preset.Preset
	sawConfig := false
	ensureVM = func(name string, cfg config.Config) error {
		captured = cfg.Presets
		sawConfig = true
		return nil
	}
	enterVMShell = func(name string, cfg config.Config, projectDir string, networkName string) error { return nil }

	_, err := execRoot(t, []string{"shell"})
	require.NoError(t, err)
	require.True(t, sawConfig)
	require.Empty(t, captured, "no --preset means the bare default: nothing selected")
}

func presetShellHarness(t *testing.T, onEnsure func(cfg config.Config)) {
	t.Helper()

	origPreflight, origNewConfig, origEnsure, origEnter := checkPreflight, newConfig, ensureVM, enterVMShell
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVM, enterVMShell = origPreflight, origNewConfig, origEnsure, origEnter
	})
	resetShellFlags(t)

	t.Setenv("HOME", t.TempDir())

	checkPreflight = func() error { return nil }
	newConfig = config.New
	ensureVM = func(name string, cfg config.Config) error {
		if onEnsure == nil {
			t.Fatal("ensureVM must not be called: preset resolution must fail host-side, before the first limactl call (SC-5)")
		}
		onEnsure(cfg)
		return nil
	}
	enterVMShell = func(name string, cfg config.Config, projectDir string, networkName string) error { return nil }
}

func writePreset(t *testing.T, dir, name, body string) string {
	t.Helper()
	full := filepath.Join(dir, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
	require.NoError(t, os.WriteFile(full, []byte(body), 0o600))
	return full
}

const minimalPresetBody = "name: my-agent\nmounts:\n  - path: .my-agent\n    kind: dir\n    mode: \"0700\"\n"

func TestShellCmd_PresetPathResolvesRelativeToCwd(t *testing.T) {
	presetFlag = nil
	tmp := t.TempDir()

	var captured []preset.Preset
	presetShellHarness(t, func(cfg config.Config) { captured = cfg.Presets })

	t.Chdir(tmp)
	writePreset(t, tmp, "my-agent.yaml", minimalPresetBody)

	_, err := execRoot(t, []string{"shell", "--preset", "./my-agent.yaml"})
	require.NoError(t, err)

	cwd, err := os.Getwd()
	require.NoError(t, err)
	require.Len(t, captured, 1)
	require.Equal(t, "my-agent", captured[0].Name)
	require.Equal(t, filepath.Join(cwd, "my-agent.yaml"), captured[0].SourceRef(),
		"a user preset resolves against cwd exactly as -f resolves a Dockerfile, and its provenance is the absolute path")
	require.Equal(t, minimalPresetBody, string(captured[0].SourceBytes()),
		"the hash and the marker read the exact file bytes, never a re-marshal")
}

func TestShellCmd_PresetBuiltinByName(t *testing.T) {
	presetFlag = nil

	var captured []preset.Preset
	presetShellHarness(t, func(cfg config.Config) { captured = cfg.Presets })

	_, err := execRoot(t, []string{"shell", "--preset", "claude-code"})
	require.NoError(t, err)

	require.Len(t, captured, 1)
	require.Equal(t, "claude-code", captured[0].Name)
	require.Equal(t, "claude-code", captured[0].SourceRef(),
		"a built-in's provenance is the bare name — the marker records what the user typed")
}

func TestShellCmd_PresetUserFileGoesThroughTheSameValidator(t *testing.T) {
	presetFlag = nil
	tmp := t.TempDir()

	presetShellHarness(t, nil)

	t.Chdir(tmp)
	writePreset(t, tmp, "evil.yaml", "name: evil\nmounts:\n  - path: .x/$(id > /tmp/pwned)\n    kind: dir\n    mode: \"0700\"\n")

	_, err := execRoot(t, []string{"shell", "--preset", "./evil.yaml"})
	require.Error(t, err, "opening the user-file door must not open a weaker door")
	require.Contains(t, err.Error(), "bubble: error:")
	require.Contains(t, err.Error(), "$(id > /tmp/pwned)", "the error must name the offending path")
	require.NoFileExists(t, "/tmp/pwned", "nothing in a rejected preset may execute anywhere")
}

func TestShellCmd_DuplicatePreset(t *testing.T) {
	t.Run("a repeated built-in", func(t *testing.T) {
		presetFlag = nil
		presetShellHarness(t, nil)

		_, err := execRoot(t, []string{"shell", "--preset", "claude-code", "--preset", "claude-code"})
		require.Error(t, err)
		require.Contains(t, err.Error(), "bubble: error:")
		require.Contains(t, err.Error(), "argument 1")
		require.Contains(t, err.Error(), "argument 2")
	})

	t.Run("a file whose name: collides with a built-in", func(t *testing.T) {
		presetFlag = nil
		tmp := t.TempDir()
		presetShellHarness(t, nil)

		t.Chdir(tmp)
		writePreset(t, tmp, "vendored.yaml", "name: claude-code\ninstall: |\n  echo not the real one\n")

		_, err := execRoot(t, []string{"shell", "--preset", "claude-code", "--preset", "./vendored.yaml"})
		require.Error(t, err, "identity is the decoded name:, not the argument string — a vendored file must not shadow a built-in")
		require.Contains(t, err.Error(), "claude-code")
		require.Contains(t, err.Error(), "vendored.yaml", "the error must name both arguments")
	})
}

func TestShellCmd_UnknownPresetErrorsBeforeEnsure(t *testing.T) {
	presetFlag = nil
	presetShellHarness(t, nil)

	_, err := execRoot(t, []string{"shell", "--preset", "definitely-not-a-preset"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "unknown preset")
	require.Contains(t, err.Error(), "claude-code", "the error must list the available built-ins")
	require.Contains(t, err.Error(), "cursor-agent")
}

func TestShellCmd_PresetSelectionOrderPreserved(t *testing.T) {
	run := func(t *testing.T, args ...string) []string {
		t.Helper()
		presetFlag = nil

		var captured []preset.Preset
		presetShellHarness(t, func(cfg config.Config) { captured = cfg.Presets })

		_, err := execRoot(t, append([]string{"shell"}, args...))
		require.NoError(t, err)

		names := make([]string, 0, len(captured))
		for _, p := range captured {
			names = append(names, p.Name)
		}
		return names
	}

	t.Run("cursor then claude", func(t *testing.T) {
		require.Equal(t, []string{"cursor-agent", "claude-code"},
			run(t, "--preset", "cursor-agent", "--preset", "claude-code"),
			"selection order is layer order, never sorted order")
	})

	t.Run("claude then cursor", func(t *testing.T) {
		require.Equal(t, []string{"claude-code", "cursor-agent"},
			run(t, "--preset", "claude-code", "--preset", "cursor-agent"),
			"reversing the invocation reverses the selection")
	})
}

func TestShellCmd_PresetRejectsComma(t *testing.T) {
	presetFlag = nil
	tmp := t.TempDir()
	presetShellHarness(t, nil)

	t.Chdir(tmp)
	writePreset(t, tmp, "my,agent.yaml", minimalPresetBody)

	_, err := execRoot(t, []string{"shell", "--preset", "./my,agent.yaml"})
	require.Error(t, err, "the marker joins the selection with \", \" and bubble status splits it back out")
	require.Contains(t, err.Error(), "comma")
	require.Contains(t, err.Error(), "./my,agent.yaml", "the error must name the argument")
}

func TestShellCmd_BarePresetlessShellHasEmptySelection(t *testing.T) {
	presetFlag = nil

	sawConfig := false
	var captured []preset.Preset
	presetShellHarness(t, func(cfg config.Config) {
		captured = cfg.Presets
		sawConfig = true
	})

	_, err := execRoot(t, []string{"shell"})
	require.NoError(t, err)
	require.True(t, sawConfig, "a bare shell must still reach ensureVM")
	require.Empty(t, captured, "no --preset at all is a bare sandbox, not an error")
}

func TestShellCmd_BadDockerfilePathErrorsBeforeEnsure(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origEnter := checkPreflight, newConfig, ensureVM, enterVMShell
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVM, enterVMShell = origPreflight, origNewConfig, origEnsure, origEnter
		dockerfileFlag = ""
	})

	t.Setenv("HOME", t.TempDir())

	checkPreflight = func() error { return nil }
	newConfig = config.New
	ensureVM = func(name string, cfg config.Config) error {
		t.Fatal("ensureVM must not be called when the -f path is invalid")
		return nil
	}
	enterVMShell = func(name string, cfg config.Config, projectDir string, networkName string) error { return nil }

	missing := filepath.Join(t.TempDir(), "does-not-exist.Dockerfile")
	_, err := execRoot(t, []string{"shell", "-f", missing})
	require.Error(t, err)
	require.Contains(t, err.Error(), missing)
}

func TestShellCmd_DirectoryDockerfilePathErrorsBeforeEnsure(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origEnter := checkPreflight, newConfig, ensureVM, enterVMShell
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVM, enterVMShell = origPreflight, origNewConfig, origEnsure, origEnter
		dockerfileFlag = ""
	})

	t.Setenv("HOME", t.TempDir())

	checkPreflight = func() error { return nil }
	newConfig = config.New
	ensureVM = func(name string, cfg config.Config) error {
		t.Fatal("ensureVM must not be called when the -f path is a directory")
		return nil
	}
	enterVMShell = func(name string, cfg config.Config, projectDir string, networkName string) error { return nil }

	dir := t.TempDir()
	_, err := execRoot(t, []string{"shell", "-f", dir})
	require.Error(t, err)
	require.Contains(t, err.Error(), "directory")
}

func TestShellCmd_DockerfilePathResolvesRelativeToCwd(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origEnter := checkPreflight, newConfig, ensureVM, enterVMShell
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVM, enterVMShell = origPreflight, origNewConfig, origEnsure, origEnter
		dockerfileFlag = ""
	})

	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	t.Chdir(tmp)

	rel := "My.Dockerfile"
	require.NoError(t, os.WriteFile(filepath.Join(tmp, rel), []byte("FROM debian:bookworm-slim\n"), 0o644))

	checkPreflight = func() error { return nil }
	newConfig = config.New

	var captured string
	ensureVM = func(name string, cfg config.Config) error {
		captured = cfg.DockerfilePath
		return nil
	}
	enterVMShell = func(name string, cfg config.Config, projectDir string, networkName string) error { return nil }

	_, err := execRoot(t, []string{"shell", "-f", rel})
	require.NoError(t, err)

	cwd, err := os.Getwd()
	require.NoError(t, err)
	require.True(t, filepath.IsAbs(captured))
	require.Equal(t, filepath.Join(cwd, rel), captured)
}

func TestShellCmd_ThreadsDockerfilePathToEnterVMShell(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origEnter := checkPreflight, newConfig, ensureVM, enterVMShell
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVM, enterVMShell = origPreflight, origNewConfig, origEnsure, origEnter
		dockerfileFlag = ""
	})

	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	t.Chdir(tmp)

	rel := "My.Dockerfile"
	require.NoError(t, os.WriteFile(filepath.Join(tmp, rel), []byte("FROM debian:bookworm-slim\n"), 0o644))

	checkPreflight = func() error { return nil }
	newConfig = config.New
	ensureVM = func(name string, cfg config.Config) error { return nil }

	var captured string
	enterVMShell = func(name string, cfg config.Config, projectDir string, networkName string) error {
		captured = cfg.DockerfilePath
		return nil
	}

	_, err := execRoot(t, []string{"shell", "-f", rel})
	require.NoError(t, err)

	cwd, err := os.Getwd()
	require.NoError(t, err)
	require.Equal(t, filepath.Join(cwd, rel), captured, "enterVMShell must receive the resolved -f path")

	dockerfileFlag = ""
	captured = "sentinel"
	_, err = execRoot(t, []string{"shell"})
	require.NoError(t, err)
	require.Equal(t, "", captured, "a plain `bubble shell` must pass an empty dockerfile path")
}

func TestShellCmd_ThreadsNetworkFlagToEnterVMShell(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origEnter := checkPreflight, newConfig, ensureVM, enterVMShell
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVM, enterVMShell = origPreflight, origNewConfig, origEnsure, origEnter
		networkFlag = ""
	})

	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	t.Chdir(tmp)

	checkPreflight = func() error { return nil }
	newConfig = config.New
	ensureVM = func(name string, cfg config.Config) error { return nil }

	var captured string
	enterVMShell = func(name string, cfg config.Config, projectDir string, networkName string) error {
		captured = networkName
		return nil
	}

	_, err := execRoot(t, []string{"shell", "--network", "foo"})
	require.NoError(t, err)
	require.Equal(t, "foo", captured, "enterVMShell must receive the --network value")

	networkFlag = ""
	captured = "sentinel"
	_, err = execRoot(t, []string{"shell"})
	require.NoError(t, err)
	require.Equal(t, "", captured, "a plain `bubble shell` must pass an empty network name")
}

func TestExportHelp_DistinctFromRoot(t *testing.T) {
	out, err := execRoot(t, []string{"export", "--help"})
	require.NoError(t, err)

	require.Contains(t, out, exportCmd.Long)
	require.NotContains(t, out, rootCmd.Long, "export --help must not echo root's Long description")
}

func TestExportCmd_InvokesExportChangesWithResolvedNameAndCfg(t *testing.T) {
	origPreflight, origNewConfig, origExport := checkPreflight, newConfig, exportChanges
	t.Cleanup(func() {
		checkPreflight, newConfig, exportChanges = origPreflight, origNewConfig, origExport
	})

	t.Setenv("HOME", t.TempDir())

	checkPreflight = func() error { return nil }
	newConfig = config.New

	var exportedName string
	var exportedProjectDir string
	exportChanges = func(name string, cfg config.Config, projectDir string, opts export.Options) error {
		exportedName = name
		exportedProjectDir = projectDir
		return nil
	}

	_, err := execRoot(t, []string{"export"})
	require.NoError(t, err)

	cwd, err := os.Getwd()
	require.NoError(t, err)
	expectedName, err := naming.NameWithPostfix(cwd)
	require.NoError(t, err)

	require.Equal(t, expectedName, exportedName)
	require.Equal(t, cwd, exportedProjectDir)
}

func TestExportCmd_PropagatesExportChangesError(t *testing.T) {
	origPreflight, origNewConfig, origExport := checkPreflight, newConfig, exportChanges
	t.Cleanup(func() {
		checkPreflight, newConfig, exportChanges = origPreflight, origNewConfig, origExport
	})

	t.Setenv("HOME", t.TempDir())

	checkPreflight = func() error { return nil }
	newConfig = config.New
	exportChanges = func(name string, cfg config.Config, projectDir string, opts export.Options) error {
		return errors.New("export failed")
	}

	_, err := execRoot(t, []string{"export"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "export failed")
}

func TestShellSharedResolvesSharedVMAndWritesBinding(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origEnter, origExists := checkPreflight, newConfig, ensureVM, enterVMShell, perProjectVMExists
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVM, enterVMShell, perProjectVMExists = origPreflight, origNewConfig, origEnsure, origEnter, origExists
		sharedFlag = false
	})

	t.Setenv("HOME", t.TempDir())

	checkPreflight = func() error { return nil }
	newConfig = config.New
	perProjectVMExists = func(name string) (bool, error) { return false, nil }

	var ensuredName, enteredName, enteredCfgName string
	ensureVM = func(name string, cfg config.Config) error {
		ensuredName = name
		return nil
	}
	enterVMShell = func(name string, cfg config.Config, projectDir string, networkName string) error {
		enteredName = name
		enteredCfgName = cfg.Name
		return nil
	}

	_, err := execRoot(t, []string{"shell", "--shared"})
	require.NoError(t, err)

	cwd, err := os.Getwd()
	require.NoError(t, err)
	expectedName, err := naming.NameWithPostfix(cwd)
	require.NoError(t, err)

	require.Equal(t, "bubble-shared", ensuredName)
	require.Equal(t, "bubble-shared", enteredName, "shell --shared must target the shared VM")
	require.Equal(t, expectedName, enteredCfgName, "cfg.Name must stay the cwd-derived project key")

	cfg, err := config.New(expectedName)
	require.NoError(t, err)
	b, ok, err := config.ReadBinding(cfg)
	require.NoError(t, err)
	require.True(t, ok, "a successful --shared shell must write binding.json")
	require.Equal(t, config.BindingModeShared, b.Mode)
	require.Equal(t, "bubble-shared", b.VM)
}

func TestShellFlaglessNoBindingUnchanged(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origEnter, origExists := checkPreflight, newConfig, ensureVM, enterVMShell, perProjectVMExists
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVM, enterVMShell, perProjectVMExists = origPreflight, origNewConfig, origEnsure, origEnter, origExists
		sharedFlag = false
	})

	t.Setenv("HOME", t.TempDir())

	checkPreflight = func() error { return nil }
	newConfig = config.New
	perProjectVMExists = func(name string) (bool, error) { return false, nil }

	var ensuredName string
	ensureVM = func(name string, cfg config.Config) error {
		ensuredName = name
		return nil
	}
	enterVMShell = func(name string, cfg config.Config, projectDir string, networkName string) error { return nil }

	_, err := execRoot(t, []string{"shell"})
	require.NoError(t, err)

	cwd, err := os.Getwd()
	require.NoError(t, err)
	expectedName, err := naming.NameWithPostfix(cwd)
	require.NoError(t, err)

	require.Equal(t, expectedName, ensuredName, "flagless shell must target the per-project VM")

	cfg, err := config.New(expectedName)
	require.NoError(t, err)
	_, ok, err := config.ReadBinding(cfg)
	require.NoError(t, err)
	require.False(t, ok, "flagless shell with no binding must not write binding.json")
}

func TestShellFlaglessWithSharedBindingRefuses(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origEnter := checkPreflight, newConfig, ensureVM, enterVMShell
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVM, enterVMShell = origPreflight, origNewConfig, origEnsure, origEnter
		sharedFlag = false
	})

	t.Setenv("HOME", t.TempDir())

	cwd, err := os.Getwd()
	require.NoError(t, err)
	name, err := naming.NameWithPostfix(cwd)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)
	require.NoError(t, config.WriteBinding(cfg, config.Binding{VM: "bubble-shared", Mode: config.BindingModeShared}))

	checkPreflight = func() error { return nil }
	newConfig = config.New
	ensureVM = func(name string, cfg config.Config) error {
		t.Fatal("ensureVM must not be called when a shared-bound project is run flagless")
		return nil
	}
	enterVMShell = func(name string, cfg config.Config, projectDir string, networkName string) error {
		t.Fatal("enterVMShell must not be called when a shared-bound project is run flagless")
		return nil
	}

	_, err = execRoot(t, []string{"shell"})
	require.Error(t, err, "flagless shell on a shared-bound project must refuse")
}

func TestExportAutoDetectsSharedBinding(t *testing.T) {
	origPreflight, origNewConfig, origExport := checkPreflight, newConfig, exportChanges
	t.Cleanup(func() {
		checkPreflight, newConfig, exportChanges = origPreflight, origNewConfig, origExport
	})

	t.Setenv("HOME", t.TempDir())

	cwd, err := os.Getwd()
	require.NoError(t, err)
	name, err := naming.NameWithPostfix(cwd)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)
	require.NoError(t, config.WriteBinding(cfg, config.Binding{VM: "bubble-shared", Mode: config.BindingModeShared}))

	checkPreflight = func() error { return nil }
	newConfig = config.New

	var exportedName, exportedCfgName string
	exportChanges = func(name string, cfg config.Config, projectDir string, opts export.Options) error {
		exportedName = name
		exportedCfgName = cfg.Name
		return nil
	}

	_, err = execRoot(t, []string{"export"})
	require.NoError(t, err)

	require.Equal(t, "bubble-shared", exportedName, "export must auto-target the shared VM for a shared-bound project")
	require.Equal(t, name, exportedCfgName, "cfg must stay project-keyed")
}

func TestExportNoBindingPerProject(t *testing.T) {
	origPreflight, origNewConfig, origExport := checkPreflight, newConfig, exportChanges
	t.Cleanup(func() {
		checkPreflight, newConfig, exportChanges = origPreflight, origNewConfig, origExport
	})

	t.Setenv("HOME", t.TempDir())

	checkPreflight = func() error { return nil }
	newConfig = config.New

	var exportedName string
	exportChanges = func(name string, cfg config.Config, projectDir string, opts export.Options) error {
		exportedName = name
		return nil
	}

	_, err := execRoot(t, []string{"export"})
	require.NoError(t, err)

	cwd, err := os.Getwd()
	require.NoError(t, err)
	expectedName, err := naming.NameWithPostfix(cwd)
	require.NoError(t, err)

	require.Equal(t, expectedName, exportedName, "export with no binding must target the per-project VM unchanged")
}

func TestShellSharedFilelessProjectEntersShell(t *testing.T) {
	origPreflight, origNewConfig, origEnsure, origEnter, origExists := checkPreflight, newConfig, ensureVM, enterVMShell, perProjectVMExists
	t.Cleanup(func() {
		checkPreflight, newConfig, ensureVM, enterVMShell, perProjectVMExists = origPreflight, origNewConfig, origEnsure, origEnter, origExists
		sharedFlag = false
	})

	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())

	checkPreflight = func() error { return nil }
	newConfig = config.New
	perProjectVMExists = func(name string) (bool, error) { return false, nil }
	ensureVM = func(name string, cfg config.Config) error { return nil }

	var entered bool
	enterVMShell = func(name string, cfg config.Config, projectDir string, networkName string) error {
		entered = true
		return nil
	}

	_, err := execRoot(t, []string{"shell", "--shared"})
	require.NoError(t, err)
	require.True(t, entered, "a file-less project run with --shared must still reach enterVMShell")
}

func TestDestroyFlaglessNeverTouchesSharedVM(t *testing.T) {
	origPreflight, origNewConfig, origDestroyVM, origDestroyShared, origLive, origExists := checkPreflight, newConfig, destroyVM, destroyShared, listLiveSessions, perProjectVMExists
	t.Cleanup(func() {
		checkPreflight, newConfig, destroyVM, destroyShared, listLiveSessions, perProjectVMExists = origPreflight, origNewConfig, origDestroyVM, origDestroyShared, origLive, origExists
		destroySharedFlag = false
	})

	t.Setenv("HOME", t.TempDir())

	checkPreflight = func() error { return nil }
	newConfig = config.New
	perProjectVMExists = func(name string) (bool, error) { return true, nil }
	destroyShared = func(confirmed bool) error {
		t.Fatal("flagless destroy must never invoke DestroyShared")
		return nil
	}
	listLiveSessions = func(vmName string) ([]string, error) {
		t.Fatal("flagless destroy must never enumerate shared sessions")
		return nil, nil
	}

	var destroyedName string
	destroyVM = func(name string) error {
		destroyedName = name
		return nil
	}

	_, err := execRoot(t, []string{"destroy"})
	require.NoError(t, err)

	cwd, err := os.Getwd()
	require.NoError(t, err)
	expectedName, err := naming.NameWithPostfix(cwd)
	require.NoError(t, err)

	require.Equal(t, expectedName, destroyedName, "flagless destroy must target the per-project VM")
	require.NotEqual(t, "bubble-shared", destroyedName, "flagless destroy must never target bubble-shared")
}

func TestDestroySharedRefusesLiveSession(t *testing.T) {
	origPreflight, origNewConfig, origDestroyVM, origDestroyShared, origLive := checkPreflight, newConfig, destroyVM, destroyShared, listLiveSessions
	t.Cleanup(func() {
		checkPreflight, newConfig, destroyVM, destroyShared, listLiveSessions = origPreflight, origNewConfig, origDestroyVM, origDestroyShared, origLive
		destroySharedFlag = false
	})

	t.Setenv("HOME", t.TempDir())

	checkPreflight = func() error { return nil }
	newConfig = config.New
	listLiveSessions = func(vmName string) ([]string, error) {
		require.Equal(t, "bubble-shared", vmName)
		return []string{"proj-a"}, nil
	}
	destroyVM = func(name string) error {
		t.Fatal("destroy --shared must never call DestroyVM")
		return nil
	}
	destroyShared = func(confirmed bool) error {
		t.Fatal("destroy --shared must not destroy while a session is live")
		return nil
	}

	_, err := execRoot(t, []string{"destroy", "--shared"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "proj-a")
}

func TestDestroyFlaglessSharedOnlyProjectDestroysNothing(t *testing.T) {
	origPreflight, origNewConfig, origDestroyVM, origDestroyShared, origLive, origExists := checkPreflight, newConfig, destroyVM, destroyShared, listLiveSessions, perProjectVMExists
	t.Cleanup(func() {
		checkPreflight, newConfig, destroyVM, destroyShared, listLiveSessions, perProjectVMExists = origPreflight, origNewConfig, origDestroyVM, origDestroyShared, origLive, origExists
		destroySharedFlag = false
	})

	t.Setenv("HOME", t.TempDir())

	cwd, err := os.Getwd()
	require.NoError(t, err)
	name, err := naming.NameWithPostfix(cwd)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)
	require.NoError(t, config.WriteBinding(cfg, config.Binding{VM: "bubble-shared", Mode: config.BindingModeShared}))

	checkPreflight = func() error { return nil }
	newConfig = config.New
	perProjectVMExists = func(name string) (bool, error) { return false, nil }
	destroyVM = func(name string) error {
		t.Fatal("a flagless destroy on a shared-only project must destroy nothing")
		return nil
	}
	destroyShared = func(confirmed bool) error {
		t.Fatal("a flagless destroy must never invoke DestroyShared")
		return nil
	}

	out, err := execRoot(t, []string{"destroy"})
	require.NoError(t, err)
	_ = out
}

func TestStatus_NonRunningExitsZeroAndSkipsInVMSeams(t *testing.T) {
	for _, state := range []string{"nonexistent", "stopped"} {
		t.Run(state, func(t *testing.T) {
			origPreflight, origNewConfig, origInspect, origLive, origImg, origProv, origMarker, origExists := checkPreflight, newConfig, inspectVM, listLiveSessions, imageExists, isProvisioned, imageMarkerCur, perProjectVMExists
			t.Cleanup(func() {
				checkPreflight, newConfig, inspectVM, listLiveSessions, imageExists, isProvisioned, imageMarkerCur, perProjectVMExists = origPreflight, origNewConfig, origInspect, origLive, origImg, origProv, origMarker, origExists
			})

			t.Setenv("HOME", t.TempDir())

			checkPreflight = func() error { return nil }
			newConfig = config.New
			perProjectVMExists = func(name string) (bool, error) { return false, nil }
			inspectVM = func(vmName string) (vm.Instance, error) { return vm.Instance{State: state}, nil }
			listLiveSessions = func(vmName string) ([]string, error) {
				t.Fatal("listLiveSessions must not be called when the VM is not running")
				return nil, nil
			}
			imageExists = func(vmName string, cfg config.Config) (bool, error) {
				t.Fatal("imageExists must not be called when the VM is not running")
				return false, nil
			}
			isProvisioned = func(name string) (bool, error) {
				t.Fatal("isProvisioned must not be called when the VM is not running")
				return false, nil
			}
			imageMarkerCur = func(_ string, cfg config.Config) (bool, error) {
				t.Fatal("imageMarkerCur must not be called when the VM is not running")
				return false, nil
			}

			out, err := execRoot(t, []string{"status"})
			require.NoError(t, err)
			require.Contains(t, out, state)
		})
	}
}

func TestStatus_RunningExitsZero(t *testing.T) {
	origPreflight, origNewConfig, origInspect, origLive, origImg, origProv, origMarker, origExists := checkPreflight, newConfig, inspectVM, listLiveSessions, imageExists, isProvisioned, imageMarkerCur, perProjectVMExists
	t.Cleanup(func() {
		checkPreflight, newConfig, inspectVM, listLiveSessions, imageExists, isProvisioned, imageMarkerCur, perProjectVMExists = origPreflight, origNewConfig, origInspect, origLive, origImg, origProv, origMarker, origExists
	})

	t.Setenv("HOME", t.TempDir())

	checkPreflight = func() error { return nil }
	newConfig = config.New
	perProjectVMExists = func(name string) (bool, error) { return false, nil }
	inspectVM = func(vmName string) (vm.Instance, error) { return vm.Instance{State: "running", CPUs: "12"}, nil }
	listLiveSessions = func(vmName string) ([]string, error) { return nil, nil }
	imageExists = func(vmName string, cfg config.Config) (bool, error) { return true, nil }
	isProvisioned = func(name string) (bool, error) { return true, nil }
	imageMarkerCur = func(_ string, cfg config.Config) (bool, error) { return true, nil }

	out, err := execRoot(t, []string{"status"})
	require.NoError(t, err)
	require.Contains(t, out, "running")
}

func TestStatus_NetworkLine(t *testing.T) {
	t.Run("attached when derived network exists", func(t *testing.T) {
		origPreflight, origNewConfig, origInspect, origLive, origImg, origProv, origMarker, origExists, origNet := checkPreflight, newConfig, inspectVM, listLiveSessions, imageExists, isProvisioned, imageMarkerCur, perProjectVMExists, netExists
		t.Cleanup(func() {
			checkPreflight, newConfig, inspectVM, listLiveSessions, imageExists, isProvisioned, imageMarkerCur, perProjectVMExists, netExists = origPreflight, origNewConfig, origInspect, origLive, origImg, origProv, origMarker, origExists, origNet
		})

		t.Setenv("HOME", t.TempDir())

		cwd, err := os.Getwd()
		require.NoError(t, err)
		name, err := naming.NameWithPostfix(cwd)
		require.NoError(t, err)

		checkPreflight = func() error { return nil }
		newConfig = config.New
		perProjectVMExists = func(name string) (bool, error) { return false, nil }
		inspectVM = func(vmName string) (vm.Instance, error) { return vm.Instance{State: "running"}, nil }
		listLiveSessions = func(vmName string) ([]string, error) { return nil, nil }
		imageExists = func(vmName string, cfg config.Config) (bool, error) { return true, nil }
		isProvisioned = func(name string) (bool, error) { return true, nil }
		imageMarkerCur = func(_ string, cfg config.Config) (bool, error) { return true, nil }
		netExists = func(vmName, networkName string) (bool, error) { return true, nil }

		out, err := execRoot(t, []string{"status"})
		require.NoError(t, err)
		require.Contains(t, out, network.ComposeNetwork(name))
		require.Contains(t, out, "(attached)")
		require.Equal(t, 1, strings.Count(out, "Compose network:"), "exactly one network line, no service/stack enumeration")
	})

	t.Run("none when derived network absent", func(t *testing.T) {
		origPreflight, origNewConfig, origInspect, origLive, origImg, origProv, origMarker, origExists, origNet := checkPreflight, newConfig, inspectVM, listLiveSessions, imageExists, isProvisioned, imageMarkerCur, perProjectVMExists, netExists
		t.Cleanup(func() {
			checkPreflight, newConfig, inspectVM, listLiveSessions, imageExists, isProvisioned, imageMarkerCur, perProjectVMExists, netExists = origPreflight, origNewConfig, origInspect, origLive, origImg, origProv, origMarker, origExists, origNet
		})

		t.Setenv("HOME", t.TempDir())

		checkPreflight = func() error { return nil }
		newConfig = config.New
		perProjectVMExists = func(name string) (bool, error) { return false, nil }
		inspectVM = func(vmName string) (vm.Instance, error) { return vm.Instance{State: "running"}, nil }
		listLiveSessions = func(vmName string) ([]string, error) { return nil, nil }
		imageExists = func(vmName string, cfg config.Config) (bool, error) { return true, nil }
		isProvisioned = func(name string) (bool, error) { return true, nil }
		imageMarkerCur = func(_ string, cfg config.Config) (bool, error) { return true, nil }
		netExists = func(vmName, networkName string) (bool, error) { return false, nil }

		out, err := execRoot(t, []string{"status"})
		require.NoError(t, err)
		require.Regexp(t, `Compose network:\s+none`, out)
	})

	t.Run("unknown when inspect errors", func(t *testing.T) {
		origPreflight, origNewConfig, origInspect, origLive, origImg, origProv, origMarker, origExists, origNet := checkPreflight, newConfig, inspectVM, listLiveSessions, imageExists, isProvisioned, imageMarkerCur, perProjectVMExists, netExists
		t.Cleanup(func() {
			checkPreflight, newConfig, inspectVM, listLiveSessions, imageExists, isProvisioned, imageMarkerCur, perProjectVMExists, netExists = origPreflight, origNewConfig, origInspect, origLive, origImg, origProv, origMarker, origExists, origNet
		})

		t.Setenv("HOME", t.TempDir())

		checkPreflight = func() error { return nil }
		newConfig = config.New
		perProjectVMExists = func(name string) (bool, error) { return false, nil }
		inspectVM = func(vmName string) (vm.Instance, error) { return vm.Instance{State: "running"}, nil }
		listLiveSessions = func(vmName string) ([]string, error) { return nil, nil }
		imageExists = func(vmName string, cfg config.Config) (bool, error) { return true, nil }
		isProvisioned = func(name string) (bool, error) { return true, nil }
		imageMarkerCur = func(_ string, cfg config.Config) (bool, error) { return true, nil }
		netExists = func(vmName, networkName string) (bool, error) { return false, errors.New("inspect failed") }

		out, err := execRoot(t, []string{"status"})
		require.NoError(t, err)
		require.Regexp(t, `Compose network:\s+unknown`, out)
	})
}

func TestStatus_ModeLabelSharedVsPerProject(t *testing.T) {
	t.Run("shared binding", func(t *testing.T) {
		origPreflight, origNewConfig, origInspect, origExists := checkPreflight, newConfig, inspectVM, perProjectVMExists
		t.Cleanup(func() {
			checkPreflight, newConfig, inspectVM, perProjectVMExists = origPreflight, origNewConfig, origInspect, origExists
		})

		t.Setenv("HOME", t.TempDir())

		cwd, err := os.Getwd()
		require.NoError(t, err)
		name, err := naming.NameWithPostfix(cwd)
		require.NoError(t, err)
		cfg, err := config.New(name)
		require.NoError(t, err)
		require.NoError(t, config.WriteBinding(cfg, config.Binding{VM: "bubble-shared", Mode: config.BindingModeShared}))

		checkPreflight = func() error { return nil }
		newConfig = config.New
		perProjectVMExists = func(name string) (bool, error) { return false, nil }
		inspectVM = func(vmName string) (vm.Instance, error) { return vm.Instance{State: "stopped"}, nil }

		out, err := execRoot(t, []string{"status"})
		require.NoError(t, err)
		require.Contains(t, out, "shared")
		require.Contains(t, out, "bubble-shared")
	})

	t.Run("absent binding", func(t *testing.T) {
		origPreflight, origNewConfig, origInspect := checkPreflight, newConfig, inspectVM
		t.Cleanup(func() {
			checkPreflight, newConfig, inspectVM = origPreflight, origNewConfig, origInspect
		})

		t.Setenv("HOME", t.TempDir())

		cwd, err := os.Getwd()
		require.NoError(t, err)
		expectedName, err := naming.NameWithPostfix(cwd)
		require.NoError(t, err)

		checkPreflight = func() error { return nil }
		newConfig = config.New
		inspectVM = func(vmName string) (vm.Instance, error) { return vm.Instance{State: "nonexistent"}, nil }

		out, err := execRoot(t, []string{"status"})
		require.NoError(t, err)
		require.Contains(t, out, "per-project")
		require.Contains(t, out, expectedName)
	})
}

func TestStatus_OrphanNoteInSharedMode(t *testing.T) {
	origPreflight, origNewConfig, origInspect, origExists := checkPreflight, newConfig, inspectVM, perProjectVMExists
	t.Cleanup(func() {
		checkPreflight, newConfig, inspectVM, perProjectVMExists = origPreflight, origNewConfig, origInspect, origExists
	})

	t.Setenv("HOME", t.TempDir())

	cwd, err := os.Getwd()
	require.NoError(t, err)
	name, err := naming.NameWithPostfix(cwd)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)
	require.NoError(t, config.WriteBinding(cfg, config.Binding{VM: "bubble-shared", Mode: config.BindingModeShared}))

	checkPreflight = func() error { return nil }
	newConfig = config.New
	inspectVM = func(vmName string) (vm.Instance, error) { return vm.Instance{State: "stopped"}, nil }
	perProjectVMExists = func(name string) (bool, error) { return true, nil }

	out, err := execRoot(t, []string{"status"})
	require.NoError(t, err)
	require.Contains(t, out, "still exists")
}

func TestStatus_SharedSessionCountAndOwnContainer(t *testing.T) {
	origPreflight, origNewConfig, origInspect, origLive, origImg, origProv, origMarker, origExists := checkPreflight, newConfig, inspectVM, listLiveSessions, imageExists, isProvisioned, imageMarkerCur, perProjectVMExists
	t.Cleanup(func() {
		checkPreflight, newConfig, inspectVM, listLiveSessions, imageExists, isProvisioned, imageMarkerCur, perProjectVMExists = origPreflight, origNewConfig, origInspect, origLive, origImg, origProv, origMarker, origExists
	})

	t.Setenv("HOME", t.TempDir())

	cwd, err := os.Getwd()
	require.NoError(t, err)
	name, err := naming.NameWithPostfix(cwd)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)
	require.NoError(t, config.WriteBinding(cfg, config.Binding{VM: "bubble-shared", Mode: config.BindingModeShared}))

	checkPreflight = func() error { return nil }
	newConfig = config.New
	perProjectVMExists = func(name string) (bool, error) { return false, nil }
	inspectVM = func(vmName string) (vm.Instance, error) { return vm.Instance{State: "running"}, nil }
	isProvisioned = func(name string) (bool, error) { return false, nil }
	imageMarkerCur = func(_ string, cfg config.Config) (bool, error) { return false, nil }
	imageExists = func(vmName string, cfg config.Config) (bool, error) { return false, nil }
	listLiveSessions = func(vmName string) ([]string, error) { return []string{name, "bubble-other-0000000000000000"}, nil }

	out, err := execRoot(t, []string{"status"})
	require.NoError(t, err)
	require.Contains(t, out, "Shared live sessions")
	require.Contains(t, out, "2")
	require.Contains(t, out, "yes")
}

func TestStatus_LogPrintsBubbleLogAndSilentlySkipsAbsentSetup(t *testing.T) {
	origPreflight, origNewConfig, origInspect, origExists := checkPreflight, newConfig, inspectVM, perProjectVMExists
	t.Cleanup(func() {
		checkPreflight, newConfig, inspectVM, perProjectVMExists = origPreflight, origNewConfig, origInspect, origExists
		statusLogFlag = false
	})

	t.Setenv("HOME", t.TempDir())

	cwd, err := os.Getwd()
	require.NoError(t, err)
	name, err := naming.NameWithPostfix(cwd)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(cfg.SandboxDir, 0o755))
	require.NoError(t, os.WriteFile(cfg.LogFilePath(), []byte("BUBBLE_LOG_MARKER\n"), 0o644))

	checkPreflight = func() error { return nil }
	newConfig = config.New
	perProjectVMExists = func(name string) (bool, error) { return false, nil }
	inspectVM = func(vmName string) (vm.Instance, error) { return vm.Instance{State: "nonexistent"}, nil }

	out, err := execRoot(t, []string{"status", "--log"})
	require.NoError(t, err)
	require.Contains(t, out, "BUBBLE_LOG_MARKER")
}

func TestStatus_LogNeverReadsCredentialFiles(t *testing.T) {
	origPreflight, origNewConfig, origInspect, origExists := checkPreflight, newConfig, inspectVM, perProjectVMExists
	t.Cleanup(func() {
		checkPreflight, newConfig, inspectVM, perProjectVMExists = origPreflight, origNewConfig, origInspect, origExists
		statusLogFlag = false
	})

	home := t.TempDir()
	t.Setenv("HOME", home)

	cwd, err := os.Getwd()
	require.NoError(t, err)
	name, err := naming.NameWithPostfix(cwd)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(cfg.SandboxDir, 0o755))
	require.NoError(t, os.WriteFile(cfg.LogFilePath(), []byte("BUBBLE_LOG_MARKER\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(home, ".claude.json"), []byte("SECRET_CRED_SENTINEL\n"), 0o600))

	checkPreflight = func() error { return nil }
	newConfig = config.New
	perProjectVMExists = func(name string) (bool, error) { return false, nil }
	inspectVM = func(vmName string) (vm.Instance, error) { return vm.Instance{State: "nonexistent"}, nil }

	out, err := execRoot(t, []string{"status", "--log"})
	require.NoError(t, err)
	require.NotContains(t, out, "SECRET_CRED_SENTINEL")
}

func TestStatus_LogContainerTailOnlyWhenRunning(t *testing.T) {
	t.Run("stopped skips container tail", func(t *testing.T) {
		origPreflight, origNewConfig, origInspect, origExists, origLogs := checkPreflight, newConfig, inspectVM, perProjectVMExists, sessionContainerLogs
		t.Cleanup(func() {
			checkPreflight, newConfig, inspectVM, perProjectVMExists, sessionContainerLogs = origPreflight, origNewConfig, origInspect, origExists, origLogs
			statusLogFlag = false
		})

		t.Setenv("HOME", t.TempDir())

		checkPreflight = func() error { return nil }
		newConfig = config.New
		perProjectVMExists = func(name string) (bool, error) { return false, nil }
		inspectVM = func(vmName string) (vm.Instance, error) { return vm.Instance{State: "stopped"}, nil }
		sessionContainerLogs = func(vmName, sessionLabel string) ([]byte, error) {
			t.Fatal("sessionContainerLogs must not be called when the VM is not running")
			return nil, nil
		}

		_, err := execRoot(t, []string{"status", "--log"})
		require.NoError(t, err)
	})

	t.Run("running attempts container tail", func(t *testing.T) {
		origPreflight, origNewConfig, origInspect, origExists, origLogs, origLive, origImg, origProv, origMarker := checkPreflight, newConfig, inspectVM, perProjectVMExists, sessionContainerLogs, listLiveSessions, imageExists, isProvisioned, imageMarkerCur
		t.Cleanup(func() {
			checkPreflight, newConfig, inspectVM, perProjectVMExists, sessionContainerLogs, listLiveSessions, imageExists, isProvisioned, imageMarkerCur = origPreflight, origNewConfig, origInspect, origExists, origLogs, origLive, origImg, origProv, origMarker
			statusLogFlag = false
		})

		t.Setenv("HOME", t.TempDir())

		checkPreflight = func() error { return nil }
		newConfig = config.New
		perProjectVMExists = func(name string) (bool, error) { return false, nil }
		inspectVM = func(vmName string) (vm.Instance, error) { return vm.Instance{State: "running"}, nil }
		isProvisioned = func(name string) (bool, error) { return true, nil }
		imageMarkerCur = func(_ string, cfg config.Config) (bool, error) { return true, nil }
		imageExists = func(vmName string, cfg config.Config) (bool, error) { return true, nil }
		listLiveSessions = func(vmName string) ([]string, error) { return nil, nil }
		sessionContainerLogs = func(vmName, sessionLabel string) ([]byte, error) { return []byte("CONTAINER_TAIL_MARKER\n"), nil }

		out, err := execRoot(t, []string{"status", "--log"})
		require.NoError(t, err)
		require.Contains(t, out, "CONTAINER_TAIL_MARKER")
	})
}

func TestSanitizeConsole_StripsTerminalControlSequences(t *testing.T) {
	raw := []byte("Ubuntu 26.04 LTS\r\nlima login: \x1b[22;1R\x1b[22;94R\x1b]0;title\x07\x1bPq6E616D65\x1b\\ok\n")
	got := string(sanitizeConsole(raw))

	require.NotContains(t, got, "\x1b", "no raw ESC bytes may survive (they corrupt the terminal)")
	require.NotContains(t, got, "\r", "carriage returns from the serial console are stripped")
	require.NotContains(t, got, "[22;1R", "cursor-position-report CSI sequences are stripped")
	require.Contains(t, got, "Ubuntu 26.04 LTS", "printable content is preserved")
	require.Contains(t, got, "lima login:", "printable content is preserved")
	require.Contains(t, got, "ok", "printable content after escape sequences is preserved")
}

func TestDestroy_LeftoverVMOfASharedProjectKeepsItsFiles(t *testing.T) {
	origPreflight, origNewConfig, origDestroyVM, origLeftover, origExists := checkPreflight, newConfig, destroyVM, destroyLeftoverVM, perProjectVMExists
	t.Cleanup(func() {
		checkPreflight, newConfig, destroyVM, destroyLeftoverVM, perProjectVMExists = origPreflight, origNewConfig, origDestroyVM, origLeftover, origExists
		destroySharedFlag = false
	})
	t.Setenv("HOME", t.TempDir())
	checkPreflight = func() error { return nil }
	newConfig = config.New
	cwd, err := os.Getwd()
	require.NoError(t, err)
	name, err := naming.NameWithPostfix(cwd)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)
	require.NoError(t, config.WriteBinding(cfg, config.Binding{VM: "bubble-shared", Mode: config.BindingModeShared}))

	for _, exists := range []bool{true, false} {
		perProjectVMExists = func(string) (bool, error) { return exists, nil }
		destroyVM = func(string) error {
			t.Fatal("destroy must not delete the files of a project that runs in the shared VM")
			return nil
		}
		var removed []string
		destroyLeftoverVM = func(n string) error { removed = append(removed, n); return nil }
		_, err = execRoot(t, []string{"destroy"})
		require.NoError(t, err)
		if exists {
			require.Equal(t, []string{name}, removed)
		} else {
			require.Empty(t, removed)
		}
		_, hasBinding, err := config.ReadBinding(cfg)
		require.NoError(t, err)
		require.True(t, hasBinding)
	}
}

func TestShellSharedBindingTimingDependsOnAPerProjectVM(t *testing.T) {
	for _, tc := range []struct {
		name          string
		perProjectVM  bool
		wantBoundIfOk bool
		wantBoundFail bool
	}{
		{"no per-project VM binds before the session", false, true, true},
		{"a per-project VM binds only after a clean session", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, fail := range []bool{false, true} {
				origPreflight, origNewConfig, origEnsure, origEnter, origExists := checkPreflight, newConfig, ensureVM, enterVMShell, perProjectVMExists
				t.Setenv("HOME", t.TempDir())
				checkPreflight = func() error { return nil }
				newConfig = config.New
				ensureVM = func(string, config.Config) error { return nil }
				perProjectVMExists = func(string) (bool, error) { return tc.perProjectVM, nil }
				var boundAtEntry bool
				enterVMShell = func(_ string, cfg config.Config, _ string, _ string) error {
					_, boundAtEntry, _ = config.ReadBinding(cfg)
					if fail {
						return errors.New("image build failed")
					}
					return nil
				}

				_, err := execRoot(t, []string{"shell", "--shared"})
				cwd, _ := os.Getwd()
				name, _ := naming.NameWithPostfix(cwd)
				cfg, _ := config.New(name)
				_, bound, _ := config.ReadBinding(cfg)

				checkPreflight, newConfig, ensureVM, enterVMShell, perProjectVMExists = origPreflight, origNewConfig, origEnsure, origEnter, origExists
				sharedFlag = false

				if fail {
					require.Error(t, err)
					require.Equal(t, tc.wantBoundFail, bound, "fail=%v", fail)
				} else {
					require.NoError(t, err)
					require.Equal(t, tc.wantBoundIfOk, bound)
				}
				require.Equal(t, !tc.perProjectVM, boundAtEntry, "the binding must exist before the session only when no per-project VM could be left behind")
			}
		})
	}
}
