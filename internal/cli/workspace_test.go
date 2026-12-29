package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/export"
	"bubble/internal/naming"
	"bubble/internal/vm"
)

type workspaceStart struct {
	vmName     string
	projectDir string
	cfg        config.Config
}

func workspaceFixture(t *testing.T, body string) (home string, starts *[]workspaceStart) {
	t.Helper()
	stubRunCmd(t)
	origEnsure, origEnter := ensureVM, enterVMShell
	t.Cleanup(func() {
		ensureVM, enterVMShell = origEnsure, origEnter
		workspaceFlag, withFlag, asFlag, dockerfileFlag = "", nil, "", ""
		forgetWorkspaceFlag(rootCmd)
	})
	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	t.Setenv("HOME", home)
	for _, repo := range []string{"app", "lib", "docs", "elsewhere"} {
		makeGitRepo(t, filepath.Join(home, repo))
	}
	dir := filepath.Join(home, ".config", "bubble", "workspaces")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "acme.yaml"), []byte(body), 0o600))
	t.Chdir(filepath.Join(home, "elsewhere"))

	starts = &[]workspaceStart{}
	enterVMShell = func(name string, cfg config.Config, projectDir string, networkName string) error {
		*starts = append(*starts, workspaceStart{vmName: name, projectDir: projectDir, cfg: cfg})
		return nil
	}
	return home, starts
}

func forgetWorkspaceFlag(cmd *cobra.Command) {
	if f := cmd.Flags().Lookup("ws"); f != nil {
		f.Changed = false
	}
	for _, sub := range cmd.Commands() {
		forgetWorkspaceFlag(sub)
	}
}

func stderrOf(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	require.NoError(t, err)
	orig := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = orig }()
	fn()
	require.NoError(t, w.Close())
	out, err := io.ReadAll(r)
	require.NoError(t, err)
	return string(out)
}

func TestWorkspaceShellStartsTheMainRepoFromAnyFolder(t *testing.T) {
	home, starts := workspaceFixture(t, "main: ~/app\npresets: [claude-code]\nrepos:\n  - path: ~/lib\n    writable: true\n")

	_, err := execRoot(t, []string{"shell", "--ws", "acme", "--with", "../docs", "--preset", "github-cli"})
	require.NoError(t, err)
	require.Len(t, *starts, 1)
	got := (*starts)[0]

	want, err := naming.NameWithPostfix(filepath.Join(home, "app"))
	require.NoError(t, err)
	require.Equal(t, want, got.vmName, "the workspace must use the sandbox of its main folder")
	require.Equal(t, filepath.Join(home, "app"), got.projectDir)
	require.Equal(t, []config.Repo{
		{Name: "lib", Path: filepath.Join(home, "lib"), Writable: true},
		{Name: "docs", Path: filepath.Join(home, "docs")},
	}, got.cfg.AddedRepos)
	require.Len(t, got.cfg.Presets, 2)
	require.Equal(t, "claude-code", got.cfg.Presets[0].Name)
	require.Equal(t, "github-cli", got.cfg.Presets[1].Name)
}

func TestWorkspaceSharedIsRecordedForTheMainFolder(t *testing.T) {
	home, starts := workspaceFixture(t, "main: ~/app\nshared: true\n")

	_, err := execRoot(t, []string{"shell", "--ws", "acme"})
	require.NoError(t, err)
	require.Equal(t, "bubble-shared", (*starts)[0].vmName)

	name, err := naming.NameWithPostfix(filepath.Join(home, "app"))
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)
	binding, bound, err := config.ReadBinding(cfg)
	require.NoError(t, err)
	require.True(t, bound)
	require.Equal(t, config.BindingModeShared, binding.Mode)
}

func TestWorkspacePresetsIgnoreTheCurrentFolder(t *testing.T) {
	home, starts := workspaceFixture(t, "main: ~/app\npresets: [my-agent]\n")
	writePreset(t, filepath.Join(home, "elsewhere"), "my-agent.yaml", minimalPresetBody)
	writePreset(t, filepath.Join(home, "app"), "my-agent.yaml", minimalPresetBody)

	_, err := execRoot(t, []string{"shell", "--ws", "acme"})
	require.ErrorContains(t, err, "unknown preset")
	require.ErrorContains(t, err, "acme.yaml")
	require.Empty(t, *starts)
}

func TestWorkspaceRefusesAPresetGivenTwice(t *testing.T) {
	_, starts := workspaceFixture(t, "main: ~/app\npresets: [claude-code]\n")

	_, err := execRoot(t, []string{"shell", "--ws", "acme", "--preset", "claude-code"})
	require.ErrorContains(t, err, "already part of the workspace")
	require.Empty(t, *starts)
}

func TestWorkspaceNamesStoredReposItDoesNotList(t *testing.T) {
	home, _ := workspaceFixture(t, "main: ~/app\nrepos: [{path: ~/lib}]\n")
	name, err := naming.NameWithPostfix(filepath.Join(home, "app"))
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)
	require.NoError(t, config.WriteRepos(cfg, config.Repos{Main: "app", Added: []config.Repo{
		{Name: "lib", Path: filepath.Join(home, "lib")},
		{Name: "docs", Path: filepath.Join(home, "docs")},
	}}))

	out := stderrOf(t, func() {
		_, err = execRoot(t, []string{"shell", "--ws", "acme"})
	})
	require.NoError(t, err)
	require.Contains(t, out, "bubble repo rm docs --ws acme")
	require.NotContains(t, out, "bubble repo rm lib")
}

func TestShellHintsAtTheWorkspaceOfThisFolder(t *testing.T) {
	home, _ := workspaceFixture(t, "main: ~/app\n")
	start := func(args ...string) string {
		return stderrOf(t, func() {
			_, err := execRoot(t, args)
			require.NoError(t, err)
		})
	}

	require.NotContains(t, start("shell"), "main repo of workspace")
	t.Chdir(filepath.Join(home, "app"))
	hint := start("shell")
	require.Contains(t, hint, "bubble shell --ws acme")
	require.Contains(t, hint, "repos, presets and Dockerfile")
	require.NotContains(t, start("shell", "--ws", "acme"), "main repo of workspace")
}

func TestWorkspaceRunUsesTheMainRepo(t *testing.T) {
	home, _ := workspaceFixture(t, "main: ~/app\n")
	var gotVM, gotDir string
	runVMCommand = func(vmName string, cfg config.Config, projectDir string, networkName string, command []string, mode vm.WorkspaceMode) error {
		gotVM, gotDir = vmName, projectDir
		require.Equal(t, []string{"make", "-w"}, command)
		return nil
	}

	_, err := execRoot(t, []string{"run", "--ws", "acme", "--", "make", "-w"})
	require.NoError(t, err)
	want, err := naming.NameWithPostfix(filepath.Join(home, "app"))
	require.NoError(t, err)
	require.Equal(t, want, gotVM)
	require.Equal(t, filepath.Join(home, "app"), gotDir)
}

func TestWorkspaceAsAndItsOverride(t *testing.T) {
	_, starts := workspaceFixture(t, "main: ~/app\nas: api\n")

	_, err := execRoot(t, []string{"shell", "--ws", "acme"})
	require.NoError(t, err)
	_, err = execRoot(t, []string{"shell", "--ws", "acme", "--as", "web"})
	require.NoError(t, err)
	require.Equal(t, "api", (*starts)[0].cfg.MainRepo)
	require.Equal(t, "web", (*starts)[1].cfg.MainRepo)
}

func TestWorkspaceFlagsStartAtTheCurrentFolder(t *testing.T) {
	home, starts := workspaceFixture(t, "main: ~/app\n")
	odd := filepath.Join(home, "a=b")
	require.NoError(t, os.MkdirAll(odd, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(odd, "Dockerfile.dev"), []byte("FROM scratch\n"), 0o600))
	t.Chdir(odd)

	_, err := execRoot(t, []string{"shell", "--ws", "acme", "-f", "Dockerfile.dev", "--with", "../docs"})
	require.NoError(t, err)
	got := (*starts)[0].cfg
	require.Equal(t, filepath.Join(odd, "Dockerfile.dev"), got.DockerfilePath)
	require.Equal(t, []config.Repo{{Name: "docs", Path: filepath.Join(home, "docs")}}, got.AddedRepos)
}

func TestWorkspaceDockerfileAndItsOverride(t *testing.T) {
	home, starts := workspaceFixture(t, "main: ~/app\ndockerfile: ~/app/Dockerfile.dev\n")
	fromFile := filepath.Join(home, "app", "Dockerfile.dev")
	fromFlag := filepath.Join(home, "elsewhere", "Dockerfile.other")

	_, err := execRoot(t, []string{"shell", "--ws", "acme"})
	require.ErrorContains(t, err, "cannot read Dockerfile")
	require.ErrorContains(t, err, "while starting workspace acme")

	require.NoError(t, os.Mkdir(fromFile, 0o755))
	_, err = execRoot(t, []string{"shell", "--ws", "acme"})
	require.ErrorContains(t, err, "dockerfile: path")
	require.ErrorContains(t, err, "is a directory")
	require.ErrorContains(t, err, "while starting workspace acme")
	require.NoError(t, os.Remove(fromFile))
	require.Empty(t, *starts)

	require.NoError(t, os.WriteFile(fromFile, []byte("FROM scratch\n"), 0o600))
	require.NoError(t, os.WriteFile(fromFlag, []byte("FROM scratch\n"), 0o600))
	_, err = execRoot(t, []string{"shell", "--ws", "acme"})
	require.NoError(t, err)
	_, err = execRoot(t, []string{"shell", "--ws", "acme", "-f", "Dockerfile.other"})
	require.NoError(t, err)
	require.Len(t, *starts, 2)
	require.Equal(t, fromFile, (*starts)[0].cfg.DockerfilePath)
	require.Equal(t, fromFlag, (*starts)[1].cfg.DockerfilePath)
}

func TestDockerfileFlagWinsWhenTheWorkspaceDockerfileIsMissing(t *testing.T) {
	home, starts := workspaceFixture(t, "main: ~/app\ndockerfile: ~/app/Dockerfile.dev\n")
	fromFlag := filepath.Join(home, "elsewhere", "Dockerfile.other")
	require.NoError(t, os.WriteFile(fromFlag, []byte("FROM scratch\n"), 0o600))

	_, err := execRoot(t, []string{"shell", "--ws", "acme", "-f", "Dockerfile.other"})
	require.NoError(t, err)
	require.Len(t, *starts, 1)
	require.Equal(t, fromFlag, (*starts)[0].cfg.DockerfilePath)
}

func TestWorkspaceRunUsesTheWorkspaceDockerfile(t *testing.T) {
	home, _ := workspaceFixture(t, "main: ~/app\ndockerfile: ~/app/Dockerfile.dev\n")
	fromFile := filepath.Join(home, "app", "Dockerfile.dev")
	require.NoError(t, os.WriteFile(fromFile, []byte("FROM scratch\n"), 0o600))
	var got string
	runVMCommand = func(_ string, cfg config.Config, _ string, _ string, _ []string, _ vm.WorkspaceMode) error {
		got = cfg.DockerfilePath
		return nil
	}

	_, err := execRoot(t, []string{"run", "--ws", "acme", "--", "true"})
	require.NoError(t, err)
	require.Equal(t, fromFile, got)
}

func TestWorkspaceSetsAStoredWritableRepoBackToReadOnly(t *testing.T) {
	home, starts := workspaceFixture(t, "main: ~/app\nrepos: [{path: ~/lib}]\n")
	name, err := naming.NameWithPostfix(filepath.Join(home, "app"))
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)
	lib := config.Repo{Name: "lib", Path: filepath.Join(home, "lib"), Writable: true}
	require.NoError(t, config.WriteRepos(cfg, config.Repos{Main: "app", Added: []config.Repo{lib}}))

	_, err = execRoot(t, []string{"shell", "--ws", "acme"})
	require.NoError(t, err)
	lib.Writable = false
	require.Equal(t, []config.RepoAdd{{Repo: lib, SetMode: true}}, (*starts)[0].cfg.RepoAdds)
}

func TestWorkspaceRefusesARepoInTheFileAndInWith(t *testing.T) {
	_, starts := workspaceFixture(t, "main: ~/app\nrepos: [{path: ~/lib}]\n")

	_, err := execRoot(t, []string{"shell", "--ws", "acme", "--with", "../lib:rw"})
	require.ErrorContains(t, err, "--with ../lib:rw: this repo is already in workspace acme")
	require.Empty(t, *starts)
}

func TestShellHintSaysWhenMainIsSpelledDifferently(t *testing.T) {
	home, _ := workspaceFixture(t, "main: ~/link\n")
	require.NoError(t, os.Symlink(filepath.Join(home, "app"), filepath.Join(home, "link")))
	t.Chdir(filepath.Join(home, "app"))

	out := stderrOf(t, func() {
		_, err := execRoot(t, []string{"shell"})
		require.NoError(t, err)
	})
	require.Contains(t, out, "uses a different sandbox")
	require.Contains(t, out, filepath.Join(home, "link"))
}

func TestAnEmptyWorkspaceNameIsRefused(t *testing.T) {
	_, starts := workspaceFixture(t, "main: ~/app\n")
	runVMCommand = func(string, config.Config, string, string, []string, vm.WorkspaceMode) error {
		t.Fatal("an empty --ws must not start the current folder")
		return nil
	}

	_, err := execRoot(t, []string{"shell", "--ws", ""})
	require.ErrorContains(t, err, "is not allowed")
	_, err = execRoot(t, []string{"run", "--ws", "", "--", "true"})
	require.ErrorContains(t, err, "is not allowed")
	require.Empty(t, *starts)
}

func TestWorkspaceErrorsSayWhereToRemoveARepo(t *testing.T) {
	home, _ := workspaceFixture(t, "main: ~/app\nrepos: [{path: ~/lib, name: acme-lib}]\n")
	name, err := naming.NameWithPostfix(filepath.Join(home, "app"))
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)
	require.NoError(t, config.WriteRepos(cfg, config.Repos{Main: "app", Added: []config.Repo{{Name: "lib", Path: filepath.Join(home, "lib")}}}))

	_, err = execRoot(t, []string{"shell", "--ws", "acme"})
	require.ErrorContains(t, err, "bubble repo rm lib")
	require.ErrorContains(t, err, "add --ws acme to the bubble commands")
}

func stubVar[T any](t *testing.T, target *T, value T) {
	t.Helper()
	orig := *target
	*target = value
	t.Cleanup(func() { *target = orig })
}

func TestOtherCommandsActOnTheWorkspace(t *testing.T) {
	home, _ := workspaceFixture(t, "main: ~/app\n")
	app := filepath.Join(home, "app")
	require.NoError(t, os.WriteFile(filepath.Join(app, "compose.yaml"), []byte("services:\n  db:\n    image: postgres\n"), 0o600))
	want, err := naming.NameWithPostfix(app)
	require.NoError(t, err)
	cfg, err := config.New(want)
	require.NoError(t, err)
	require.NoError(t, config.WriteRepos(cfg, config.Repos{Main: "app"}))

	destroySharedFlag = false
	destroyCmd.Flags().Lookup("shared").Changed = false

	var names, dirs []string
	saw := func(name, dir string) error {
		names, dirs = append(names, name), append(dirs, dir)
		return nil
	}
	stop := errors.New("stop here")
	stubVar(t, &exportChanges, func(name string, _ config.Config, dir string, _ export.Options) error { return saw(name, dir) })
	stubVar(t, &destroyVM, func(name string) error { return saw(name, app) })
	stubVar(t, &ensureExistingSandbox, func(string, config.Config) error { return nil })
	stubVar(t, &resetWorkspace, func(name string, _ config.Config, dir string, _ bool) error { return saw(name, dir) })
	stubVar(t, &sandboxVMExists, func(string) (bool, error) { return false, nil })
	stubVar(t, &removeRepo, func(name string, _ config.Config, _ string, _, _ bool) error { return saw(name, app) })
	stubVar(t, &inspectVM, func(name string) (vm.Instance, error) { return vm.Instance{}, errors.Join(saw(name, app), stop) })
	stubVar(t, &ensureVMObserving, func(name string, _ config.Config) error { return errors.Join(saw(name, app), stop) })

	for _, args := range [][]string{
		{"export"}, {"destroy"}, {"reset"}, {"status"}, {"repo", "rm", "lib"},
		{"compose", "up"}, {"compose", "down"}, {"compose", "logs"}, {"compose", "ps"}, {"compose", "restart"},
	} {
		names, dirs = nil, nil
		if _, err := execRoot(t, append(args, "--ws", "acme")); err != nil {
			require.ErrorIs(t, err, stop, args)
		}
		require.Equal(t, []string{want}, names, args)
		require.Equal(t, []string{app}, dirs, args)

		names = nil
		_, err := execRoot(t, append(args, "--ws", ""))
		require.ErrorContains(t, err, "is not allowed", args)
		require.Empty(t, names, args)
	}

	out, err := execRoot(t, []string{"repo", "ls", "--ws", "acme"})
	require.NoError(t, err)
	require.Contains(t, out, app)
}

func TestDestroyRefusesSharedWithAWorkspace(t *testing.T) {
	workspaceFixture(t, "main: ~/app\n")
	t.Cleanup(func() {
		destroySharedFlag = false
		destroyCmd.Flags().Lookup("shared").Changed = false
	})
	stubVar(t, &destroyShared, func(bool) error {
		t.Fatal("the shared VM must not be destroyed")
		return nil
	})

	_, err := execRoot(t, []string{"destroy", "--shared", "--ws", "acme"})
	require.ErrorContains(t, err, "[shared ws]")
}

func TestComposeFileStartsAtTheCurrentFolder(t *testing.T) {
	home, _ := workspaceFixture(t, "main: ~/app\n")
	t.Cleanup(func() { composeFileFlag = "" })
	require.NoError(t, os.WriteFile(filepath.Join(home, "app", "dev.yaml"), []byte("services:\n  db:\n    image: postgres\n"), 0o600))
	stubVar(t, &ensureVMObserving, func(string, config.Config) error { return nil })
	var file string
	stubVar(t, &composeUp, func(_ string, _ config.Config, _ string, rel string, _ []string) error {
		file = rel
		return nil
	})

	_, err := execRoot(t, []string{"compose", "up", "--ws", "acme", "-f", "../app/dev.yaml"})
	require.NoError(t, err)
	require.Equal(t, "dev.yaml", file)
	_, err = execRoot(t, []string{"compose", "up", "--ws", "acme", "-f", "dev.yaml"})
	require.ErrorContains(t, err, filepath.Join(home, "elsewhere", "dev.yaml"))
}

func TestWorkspaceErrorsKeepTheirType(t *testing.T) {
	workspaceFixture(t, "main: ~/app\n")
	cause := errors.New("run `bubble export --pending=applied`")
	stubVar(t, &exportChanges, func(string, config.Config, string, export.Options) error { return cause })

	_, err := execRoot(t, []string{"export", "--ws", "acme"})
	require.ErrorIs(t, err, cause)
	require.ErrorContains(t, err, "add --ws acme")
}

func TestStartNamesTheWorkspace(t *testing.T) {
	home, _ := workspaceFixture(t, "main: ~/app\n")
	line := "bubble: workspace acme (main: " + filepath.Join(home, "app") + ")\n"
	for _, args := range [][]string{{"shell"}, {"run", "--", "true"}} {
		out := stderrOf(t, func() {
			_, err := execRoot(t, args)
			require.NoError(t, err)
		})
		require.NotContains(t, out, "bubble: workspace")

		withWs := append([]string{args[0], "--ws", "acme"}, args[1:]...)
		out = stderrOf(t, func() {
			_, err := execRoot(t, withWs)
			require.NoError(t, err)
		})
		require.Contains(t, out, line)
	}
}

func TestStatusNamesTheWorkspaceOfTheSandbox(t *testing.T) {
	home, _ := workspaceFixture(t, "main: ~/app\n")
	stubVar(t, &inspectVM, func(string) (vm.Instance, error) { return vm.Instance{State: "stopped"}, nil })

	out, err := execRoot(t, []string{"status"})
	require.NoError(t, err)
	require.NotContains(t, out, "Named workspace:")
	t.Chdir(filepath.Join(home, "app"))
	out, err = execRoot(t, []string{"status"})
	require.NoError(t, err)
	require.Regexp(t, `(?m)^Named workspace:\s+acme$`, out)
}

func TestLsNamesWorkspaces(t *testing.T) {
	home, _ := workspaceFixture(t, "main: ~/app\n")
	dir := filepath.Join(home, ".config", "bubble", "workspaces")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "beta.yaml"), []byte("main: ~/docs\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "twin.yaml"), []byte("main: ~/docs\n"), 0o600))
	own, err := naming.NameWithPostfix(filepath.Join(home, "app"))
	require.NoError(t, err)
	shared, err := naming.NameWithPostfix(filepath.Join(home, "docs"))
	require.NoError(t, err)
	cfg, err := config.New(shared)
	require.NoError(t, err)
	require.NoError(t, config.WriteBinding(cfg, config.Binding{VM: vm.SharedVMName, Mode: config.BindingModeShared}))

	stubVar(t, &listBubbleVMs, func() ([]vm.FleetVM, error) {
		return []vm.FleetVM{
			{Name: own, State: "running"}, {Name: "bubble-other-1", State: "stopped"},
			{Name: shared, State: "stopped"}, {Name: vm.SharedVMName, State: "running"},
		}, nil
	})
	stubVar(t, &listVMContainers, func(name string) ([]vm.ContainerRow, error) {
		if name == own {
			return []vm.ContainerRow{{Project: own, Service: "web"}, {Session: own}}, nil
		}
		return []vm.ContainerRow{{Project: shared, Service: "db"}, {Session: shared}}, nil
	})

	out, err := execRoot(t, []string{"ls"})
	require.NoError(t, err)
	require.Regexp(t, `(?m)^  `+own+` .*workspace: acme$`, out)
	require.Equal(t, 1, strings.Count(out, "acme"), "a VM of one project names its workspace once")
	require.Regexp(t, `(?m)^  bubble-other-1 .*unknown$`, out)
	require.Regexp(t, `(?m)^  `+shared+` .*unknown$`, out, "the old VM of a project that moved to the shared VM")
	require.Regexp(t, `(?m)^  bubble-shared .*workspace: beta, twin$`, out)
	require.Contains(t, out, shared+" (workspace: beta, twin)")
	require.Regexp(t, `(?m)^      session .*workspace: beta, twin$`, out)
}

func TestDestroyWorksWithoutTheMainFolder(t *testing.T) {
	home, _ := workspaceFixture(t, "main: ~/app\n")
	want, err := naming.NameWithPostfix(filepath.Join(home, "app"))
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(filepath.Join(home, "app")))
	require.NoError(t, os.WriteFile(filepath.Join(home, ".config", "bubble", "workspaces", "twin.yaml"), []byte("main: ~/app\n"), 0o600))
	destroySharedFlag = false
	destroyCmd.Flags().Lookup("shared").Changed = false
	var destroyed string
	stubVar(t, &destroyVM, func(name string) error {
		destroyed = name
		return nil
	})

	_, err = execRoot(t, []string{"destroy", "--ws", "acme"})
	require.NoError(t, err)
	require.Equal(t, want, destroyed)
}

func TestRepoCommandsNameTheWorkspaceInTheirHints(t *testing.T) {
	home, _ := workspaceFixture(t, "main: ~/app\nrepos: [{path: ~/lib}]\n")
	out, err := execRoot(t, []string{"repo", "ls", "--ws", "acme"})
	require.NoError(t, err)
	require.Contains(t, out, "`bubble shell --ws acme`")

	name, err := naming.NameWithPostfix(filepath.Join(home, "app"))
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)
	require.NoError(t, config.WriteRepos(cfg, config.Repos{Main: "app", Added: []config.Repo{
		{Name: "lib", Path: filepath.Join(home, "lib")},
		{Name: "docs", Path: filepath.Join(home, "docs")},
	}}))
	stubVar(t, &sandboxVMExists, func(string) (bool, error) { return false, nil })
	stubVar(t, &removeRepo, func(string, config.Config, string, bool, bool) error { return nil })

	out, err = execRoot(t, []string{"repo", "rm", "lib", "--ws", "acme"})
	require.NoError(t, err)
	require.Contains(t, out, "workspace acme still lists this repo")
	out, err = execRoot(t, []string{"repo", "rm", "docs", "--ws", "acme"})
	require.NoError(t, err)
	require.NotContains(t, out, "still lists")
}

func TestAddedReposMayNotHoldTheSettings(t *testing.T) {
	home, starts := workspaceFixture(t, "main: ~/app\nrepos: [{path: ~/.config, name: conf}]\n")
	makeGitRepo(t, filepath.Join(home, ".config"))

	_, err := execRoot(t, []string{"shell", "--ws", "acme"})
	require.ErrorContains(t, err, "holds bubble's own settings")

	forgetWorkspaceFlag(rootCmd)
	for _, mode := range []string{":ro", ":rw"} {
		withFlag = nil
		_, err = execRoot(t, []string{"shell", "--with", "~/.config=conf" + mode})
		require.ErrorContains(t, err, "holds bubble's own settings")
	}
	require.Empty(t, *starts)
}

func TestExportNotesSayToAddTheWorkspace(t *testing.T) {
	workspaceFixture(t, "main: ~/app\n")
	note, info := "", ""
	var fail error
	stubVar(t, &exportChanges, func(_ string, _ config.Config, _ string, opts export.Options) error {
		fmt.Fprintln(opts.NoteWriter, note)
		fmt.Fprintln(opts.InfoWriter, info)
		return fail
	})
	run := func() (string, error) {
		var err error
		out := stderrOf(t, func() { _, err = execRoot(t, []string{"export", "--ws", "acme"}) })
		return out, err
	}

	out, err := run()
	require.NoError(t, err)
	require.NotContains(t, out, "add --ws acme")

	note = "run `bubble run --sync`"
	out, err = run()
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(out, "add --ws acme"))

	fail = errors.New("then `bubble export`")
	out, err = run()
	require.ErrorContains(t, err, "add --ws acme")
	require.NotContains(t, out, "add --ws acme", "the error already says it")

	note, info, fail = "", "run `bubble export --apply`", nil
	out, err = run()
	require.NoError(t, err)
	require.Contains(t, out, "add --ws acme")
}

func TestAStoredRepoWithTheSettingsCannotBeAppliedButCanBeRemoved(t *testing.T) {
	home, _ := workspaceFixture(t, "main: ~/app\n")
	t.Cleanup(func() { exportApply, exportRepo, exportStdout = false, "", false })
	conf := makeGitRepo(t, filepath.Join(home, ".config"))
	name, err := naming.NameWithPostfix(filepath.Join(home, "app"))
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)
	require.NoError(t, config.WriteRepos(cfg, config.Repos{Main: "app", Added: []config.Repo{
		{Name: "conf", Path: conf, Writable: true},
		{Name: "lib", Path: filepath.Join(home, "lib"), Writable: true},
	}}))
	var exported []export.Options
	stubVar(t, &exportChanges, func(_ string, _ config.Config, _ string, opts export.Options) error {
		exported = append(exported, opts)
		return nil
	})
	removed := ""
	stubVar(t, &sandboxVMExists, func(string) (bool, error) { return false, nil })
	stubVar(t, &removeRepo, func(_ string, _ config.Config, repo string, _, _ bool) error {
		removed = repo
		return nil
	})

	_, err = execRoot(t, []string{"shell", "--ws", "acme"})
	require.ErrorContains(t, err, "bubble repo rm conf")
	for _, args := range [][]string{{"--apply"}, {"--apply", "--repo", "conf"}} {
		_, err = execRoot(t, append([]string{"export", "--ws", "acme"}, args...))
		require.ErrorContains(t, err, "nothing was applied")
	}
	require.Empty(t, exported)

	_, err = execRoot(t, []string{"export", "--ws", "acme", "--apply", "--repo", "lib"})
	require.NoError(t, err)
	exportApply = false
	_, err = execRoot(t, []string{"export", "--ws", "acme", "--repo", "conf"})
	require.NoError(t, err)
	require.Len(t, exported, 2)

	_, err = execRoot(t, []string{"repo", "rm", "conf", "--ws", "acme"})
	require.NoError(t, err)
	require.Equal(t, "conf", removed)
}
