package cli

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/naming"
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
	enterVMShell = func(name string, projectDir string, dockerfilePath string) error { return nil }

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
	ensureVM = func(name string, cfg config.Config, projectDir string) error {
		ensuredName = name
		return nil
	}
	enterVMShell = func(name string, projectDir string, dockerfilePath string) error {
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
	ensureVM = func(name string, cfg config.Config, projectDir string) error { return nil }
	enterVMShell = func(name string, projectDir string, dockerfilePath string) error { return errors.New("attach failed") }

	_, err := execRoot(t, []string{"shell"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "attach failed")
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
	ensureVM = func(name string, cfg config.Config, projectDir string) error {
		t.Fatal("ensureVM must not be called when the -f path is invalid")
		return nil
	}
	enterVMShell = func(name string, projectDir string, dockerfilePath string) error { return nil }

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
	ensureVM = func(name string, cfg config.Config, projectDir string) error {
		t.Fatal("ensureVM must not be called when the -f path is a directory")
		return nil
	}
	enterVMShell = func(name string, projectDir string, dockerfilePath string) error { return nil }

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
	ensureVM = func(name string, cfg config.Config, projectDir string) error {
		captured = cfg.DockerfilePath
		return nil
	}
	enterVMShell = func(name string, projectDir string, dockerfilePath string) error { return nil }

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
	ensureVM = func(name string, cfg config.Config, projectDir string) error { return nil }

	var captured string
	enterVMShell = func(name string, projectDir string, dockerfilePath string) error {
		captured = dockerfilePath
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
	exportChanges = func(name string, cfg config.Config, projectDir string) error {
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
	exportChanges = func(name string, cfg config.Config, projectDir string) error {
		return errors.New("export failed")
	}

	_, err := execRoot(t, []string{"export"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "export failed")
}
