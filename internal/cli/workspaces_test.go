package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/naming"
	"bubble/internal/preset"
	"bubble/internal/vm"
	"bubble/internal/workspace"
)

func runWorkspaces(t *testing.T, args ...string) (out, notes string, err error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd := newWorkspacesCmd()
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs(args)
	err = cmd.Execute()
	return stdout.String(), stderr.String(), err
}

func workspacesFixture(t *testing.T) (home string, starts *[]workspaceStart) {
	t.Helper()
	home, starts = workspaceFixture(t, "")
	require.NoError(t, os.Remove(filepath.Join(home, ".config", "bubble", "workspaces", "acme.yaml")))
	t.Chdir(filepath.Join(home, "app"))
	return home, starts
}

func savePresetFile(t *testing.T, dir, name string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o755))
	file := filepath.Join(dir, name+".yaml")
	require.NoError(t, os.WriteFile(file, []byte("name: "+name+"\ninstall: echo hi\n"), 0o644))
	t.Cleanup(func() { os.Remove(file) })
	return file
}

func sandboxConfig(t *testing.T, folder string) config.Config {
	t.Helper()
	name, err := naming.NameWithPostfix(folder)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)
	return cfg
}

func TestWorkspacesCreateSavesTheOptionsOfShell(t *testing.T) {
	home, starts := workspacesFixture(t)
	require.NoError(t, os.WriteFile(filepath.Join(home, "app", "Dockerfile.dev"), []byte("FROM x\n"), 0o644))
	origPreflight, origEnsure := checkPreflight, ensureVM
	t.Cleanup(func() { checkPreflight, ensureVM = origPreflight, origEnsure })
	checkPreflight = func() error { return errors.New("must not check for Lima") }
	ensureVM = func(string, config.Config) error { return errors.New("must not start a VM") }

	out, notes, err := runWorkspaces(t, "create", "acme", "--preset", "claude-code", "--with", "../lib", "--with", "~/docs=manual:rw",
		"-f", "Dockerfile.dev", "--as", "main-app", "--shared", "--allow", "GitHub.com", "--allow", "github.com")
	require.NoError(t, err)
	require.Equal(t, `main: ~/app
presets:
  - claude-code
repos:
  - path: ~/lib
  - path: ~/docs
    name: manual
    writable: true
dockerfile: ~/app/Dockerfile.dev
allow:
  - github.com
as: main-app
shared: true
`, out)
	require.Contains(t, notes, "bubble shell --ws acme")
	require.NotContains(t, notes, "taking over")
	require.NotContains(t, notes, "every site")
	require.NoDirExists(t, filepath.Join(home, ".config", "bubble", "sandboxes"))

	checkPreflight, ensureVM = origPreflight, origEnsure
	t.Chdir(filepath.Join(home, "elsewhere"))
	_, err = execRoot(t, []string{"shell", "--ws", "acme"})
	require.NoError(t, err)
	got := (*starts)[0]
	require.Equal(t, vm.SharedVMName, got.vmName)
	require.Equal(t, filepath.Join(home, "app"), got.projectDir)
	require.Equal(t, "main-app", got.cfg.MainRepo)
	require.Equal(t, []config.Repo{{Name: "lib", Path: filepath.Join(home, "lib")}, {Name: "manual", Path: filepath.Join(home, "docs"), Writable: true}}, got.cfg.AddedRepos)
	require.Equal(t, []string{"github.com"}, got.cfg.AllowedSites)
}

func TestWorkspacesCreateTakesOverTheSandbox(t *testing.T) {
	home, _ := workspacesFixture(t)
	app := filepath.Join(home, "app")
	mine := savePresetFile(t, preset.UserPresetDir(), "mytool")
	byPath := savePresetFile(t, filepath.Join(app, "tools"), "local")
	dockerfile := filepath.Join(home, "Dockerfile")
	require.NoError(t, os.WriteFile(dockerfile, []byte("FROM x\n"), 0o644))
	cfg := sandboxConfig(t, app)
	require.NoError(t, config.WriteRepos(cfg, config.Repos{Main: "team/app", Added: []config.Repo{{Name: "lib", Path: filepath.Join(home, "lib"), Writable: true}}}))
	require.NoError(t, config.WriteBinding(cfg, config.Binding{VM: vm.SharedVMName, Mode: config.BindingModeShared}))
	marker := func(presets, dockerfile string) {
		require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte("hash\ntime\n"+presets+"\n"+dockerfile+"\n"), 0o644))
	}
	marker("claude-code, "+mine+", "+byPath, dockerfile)

	t.Chdir(home)
	out, notes, err := runWorkspaces(t, "create", "all", "--main", "app", "--with", "docs")
	require.NoError(t, err)
	require.Equal(t, `main: ~/app
presets:
  - claude-code
  - mytool
  - ~/app/tools/local.yaml
repos:
  - path: ~/lib
    writable: true
  - path: ~/docs
dockerfile: ~/Dockerfile
as: team/app
shared: true
`, out)
	require.Contains(t, notes, "taking over its added repos, the shared VM, the presets of its last image build, the Dockerfile of its last image build")
	require.Contains(t, notes, "app/tools/local.yaml\" is inside a project that the agent can change")
	require.Contains(t, notes, "every site")

	remove := func() {
		require.NoError(t, os.Remove(filepath.Join(home, ".config", "bubble", "workspaces", "all.yaml")))
	}
	remove()
	out, notes, err = runWorkspaces(t, "create", "all", "--main", "app", "--preset", "zsh", "-f", "")
	require.NoError(t, err)
	require.Contains(t, out, "presets:\n  - zsh\nrepos:")
	require.NotContains(t, out, "dockerfile")
	require.NotContains(t, notes, "last image build")
	remove()

	marker("claude-code, /gone/x.yaml", "")
	_, _, err = runWorkspaces(t, "create", "all", "--main", "app")
	require.ErrorContains(t, err, `used preset "/gone/x.yaml", which cannot be used now; give the presets with --preset`)
	marker("", "/gone/Dockerfile")
	_, _, err = runWorkspaces(t, "create", "all", "--main", "app")
	require.ErrorContains(t, err, `leave it out with -f ""`)

	marker("", "")
	require.NoError(t, os.RemoveAll(filepath.Join(home, "lib")))
	_, _, err = runWorkspaces(t, "create", "all", "--main", "app")
	require.ErrorContains(t, err, "bubble repo rm lib")
	require.ErrorContains(t, err, "run the bubble commands above in")
	names, err := workspace.Names()
	require.NoError(t, err)
	require.Empty(t, names)
}

func TestWorkspacesCreateRefusals(t *testing.T) {
	home, _ := workspacesFixture(t)
	savePresetFile(t, filepath.Join(home, "app"), "planted")
	require.NoError(t, os.Mkdir(filepath.Join(home, "plain"), 0o755))
	for want, args := range map[string][]string{
		"never in a project folder; move the file there, or give it by path (--preset ./planted.yaml)": {"--preset", "claude-code", "--preset", "planted"},
		"--preset argument 1 is empty": {"--preset", ""},
		"no-such":                      {"--preset", "no-such"},
		"selected twice":               {"--preset", "zsh", "--preset", "zsh"},
		`--allow https://x.org: "https://x.org" is`: {"--allow", "https://x.org"},
		"is not the top folder of a git repo":       {"--with", "../plain"},
		"is this project, or inside or around it":   {"--with", "."},
		"cannot read Dockerfile":                    {"-f", "nope"},
		"is your home folder or a folder around it": {"--main", "~"},
		"unknown flag: --network":                   {"--network", "x"},
		"repo name \"-x\" is not allowed":           {"--as=-x"},
	} {
		t.Run(want, func(t *testing.T) {
			out, _, err := runWorkspaces(t, append([]string{"create", "acme"}, args...)...)
			require.ErrorContains(t, err, want)
			require.Empty(t, out)
		})
	}
	names, err := workspace.Names()
	require.NoError(t, err)
	require.Empty(t, names)
}

func TestWorkspacesLs(t *testing.T) {
	home, _ := workspacesFixture(t)
	out, notes, err := runWorkspaces(t, "ls")
	require.NoError(t, err)
	require.Empty(t, out)
	require.Contains(t, notes, "bubble workspaces create <name>")

	_, _, err = runWorkspaces(t, "create", "good")
	require.NoError(t, err)
	dir := filepath.Join(home, ".config", "bubble", "workspaces")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "broken.yaml"), []byte("main: ~/lib\nprests: [x]\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "gone.yaml"), []byte("main: ~/no\n"), 0o600))
	out, _, err = runWorkspaces(t, "ls")
	require.NoError(t, err)
	require.Regexp(t, `(?m)^NAME +MAIN +STATUS$`, out)
	require.Regexp(t, `(?m)^good +\S+/app +ok$`, out)
	require.Regexp(t, `(?m)^broken +- +invalid$`, out)
	require.Regexp(t, `(?m)^gone +\S+/no +invalid$`, out)
	require.Contains(t, out, "prests")
	require.Contains(t, out, "does not exist")
}

func TestWorkspacesHasShortNames(t *testing.T) {
	for _, name := range []string{"workspaces", "workspace", "ws"} {
		cmd, _, err := rootCmd.Find([]string{name, "create"})
		require.NoError(t, err)
		require.Equal(t, "create", cmd.Name())
	}
}
