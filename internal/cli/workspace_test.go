package cli

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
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
		workspaceFlag, withFlag, asFlag = "", nil, ""
		shellCmd.Flags().Lookup("ws").Changed = false
		runCmd.Flags().Lookup("ws").Changed = false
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
	require.Contains(t, out, "bubble repo rm docs")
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
	require.Contains(t, start("shell"), "bubble shell --ws acme")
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
	require.ErrorContains(t, err, "commands in \""+filepath.Join(home, "app")+"\"")
}
