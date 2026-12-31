package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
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
	home, starts := workspacesFixture(t)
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
	require.Contains(t, notes, "taking over its added repos, its folder name, the shared VM, the presets of its last image build, the Dockerfile of its last image build")
	require.Contains(t, notes, "app/tools/local.yaml\" is inside a project that the agent can change")
	require.Contains(t, notes, "every site")

	remove := func() {
		require.NoError(t, os.Remove(filepath.Join(home, ".config", "bubble", "workspaces", "all.yaml")))
	}
	_, err = execRoot(t, []string{"shell", "--ws", "all"})
	require.NoError(t, err)
	got := (*starts)[0]
	require.Equal(t, vm.SharedVMName, got.vmName)
	require.Equal(t, "team/app", got.cfg.MainRepo)
	require.Equal(t, []config.Repo{{Name: "lib", Path: filepath.Join(home, "lib"), Writable: true}, {Name: "docs", Path: filepath.Join(home, "docs")}}, got.cfg.AddedRepos)
	require.Equal(t, dockerfile, got.cfg.DockerfilePath)
	require.Len(t, got.cfg.Presets, 3)
	require.Equal(t, []string{"claude-code", mine, byPath}, []string{got.cfg.Presets[0].SourceRef(), got.cfg.Presets[1].SourceRef(), got.cfg.Presets[2].SourceRef()})
	remove()

	marker(home+"/app//tools/../tools/local.yaml", home+"//Dockerfile")
	out, _, err = runWorkspaces(t, "create", "all", "--main", "app")
	require.NoError(t, err)
	require.Contains(t, out, "  - ~/app/tools/local.yaml\n")
	require.Contains(t, out, "dockerfile: ~/Dockerfile\n")
	remove()
	out, _, err = runWorkspaces(t, "create", "all", "--main", "app", "--preset", "")
	require.NoError(t, err)
	require.NotContains(t, out, "presets")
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
		"--preset argument 1 is empty": {"--preset", "", "--preset", "zsh"},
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

func TestWorkspacesCreateNotes(t *testing.T) {
	home, _ := workspacesFixture(t)
	app := filepath.Join(home, "app")
	outside := savePresetFile(t, filepath.Join(home, "outside"), "tool")
	require.NoError(t, os.Symlink(outside, filepath.Join(app, "tool.yaml")))
	require.NoError(t, os.Symlink(app, filepath.Join(home, "applink")))
	require.NoError(t, config.WriteRepos(sandboxConfig(t, app), config.Repos{Main: "app"}))

	_, notes, err := runWorkspaces(t, "create", "linked", "--main", "../applink", "--preset", "./tool.yaml")
	require.NoError(t, err)
	require.Contains(t, notes, "tool.yaml\" is inside a project that the agent can change")
	require.Contains(t, notes, "to use the existing one, give --main \""+app+"\"")
	require.NotContains(t, notes, "taking over")
}

func TestWorkspacesCreateReadsPresetWarningsOnce(t *testing.T) {
	home, _ := workspacesFixture(t)
	mine := savePresetFile(t, preset.UserPresetDir(), "zsh")
	cfg := sandboxConfig(t, filepath.Join(home, "app"))
	require.NoError(t, os.MkdirAll(cfg.SandboxDir, 0o755))
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte("hash\ntime\n"+mine+"\n\n"), 0o644))
	var warnings bytes.Buffer
	orig := preset.WarningWriter
	t.Cleanup(func() { preset.WarningWriter = orig })
	preset.WarningWriter = &warnings
	_, _, err := runWorkspaces(t, "create", "acme")
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(warnings.String(), "more than one place"))
}

func TestWorkspacesEdit(t *testing.T) {
	home, _ := workspacesFixture(t)
	dir := filepath.Join(home, ".config", "bubble", "workspaces")
	file := filepath.Join(dir, "acme.yaml")
	bin := filepath.Join(home, "my editors")
	require.NoError(t, os.Mkdir(bin, 0o755))
	script := filepath.Join(bin, "ed.sh")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\necho \"$#:$1:$2\"\ncat >\"$2\"\n"), 0o755))
	require.NoError(t, os.WriteFile(file, []byte("main: [broken\n"), 0o600))
	t.Setenv("VISUAL", "false")
	t.Setenv("EDITOR", "'"+script+"' --wait")

	edit := func(typed string, args ...string) (string, string, error) {
		var stdout, stderr bytes.Buffer
		cmd := newWorkspacesCmd()
		cmd.SilenceErrors, cmd.SilenceUsage = true, true
		cmd.SetIn(strings.NewReader(typed))
		cmd.SetOut(&stdout)
		cmd.SetErr(&stderr)
		cmd.SetArgs(append([]string{"edit"}, args...))
		err := cmd.Execute()
		return stdout.String(), stderr.String(), err
	}

	out, notes, err := edit("main: ~/app\n", "acme")
	require.NoError(t, err)
	require.Equal(t, "2:--wait:"+file+"\n", out)
	require.Contains(t, notes, "workspace acme is valid")

	_, _, err = edit("main: ~/app\nprests: [x]\n", "acme")
	require.ErrorContains(t, err, "prests")
	require.ErrorContains(t, err, "Your changes are saved")
	kept, readErr := os.ReadFile(file)
	require.NoError(t, readErr)
	require.Equal(t, "main: ~/app\nprests: [x]\n", string(kept))

	interrupted := filepath.Join(bin, "interrupted.sh")
	require.NoError(t, os.WriteFile(interrupted, []byte("#!/bin/sh\ntrap : INT\nkill -INT $$ $PPID\necho 'main: ~/app' >\"$1\"\n"), 0o755))
	t.Setenv("EDITOR", "'"+interrupted+"'")
	_, _, err = edit("", "acme")
	require.NoError(t, err, "Ctrl-C in the editor must not end bubble or lose the check")

	_, _, err = edit("", "other")
	require.ErrorContains(t, err, "there is no workspace other")
	require.NoFileExists(t, filepath.Join(dir, "other.yaml"))
	_, _, err = edit("", "../acme")
	require.ErrorContains(t, err, "is not allowed")

	t.Setenv("EDITOR", "")
	_, _, err = edit("", "acme")
	require.ErrorContains(t, err, `the editor "false" failed: exit status 1`)
	t.Setenv("VISUAL", " ")
	require.Equal(t, "vi", editorCommand())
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
