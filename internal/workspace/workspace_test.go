package workspace

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/naming"
)

func setup(t *testing.T) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	t.Setenv("HOME", home)
	require.NoError(t, os.MkdirAll(filepath.Join(home, "app"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".config", "bubble", "workspaces"), 0o755))
	return home
}

func write(t *testing.T, home, name, body string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(home, ".config", "bubble", "workspaces", name+".yaml"), []byte(body), 0o600))
}

func TestLoadReadsEveryField(t *testing.T) {
	home := setup(t)
	write(t, home, "acme", `
main: ~/app/
as: api
shared: true
dockerfile: ~/app/Dockerfile.dev
presets: [claude-code, ~/mine.yaml]
repos:
  - path: ~/lib
    name: libs/a
    writable: true
  - path: /srv/c
`)
	w, err := Load("acme")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(home, "app"), w.Main)
	require.Equal(t, "api", w.As)
	require.True(t, w.Shared)
	require.Equal(t, filepath.Join(home, "app", "Dockerfile.dev"), w.Dockerfile)
	require.Equal(t, []string{"claude-code", filepath.Join(home, "mine.yaml")}, w.Presets)
	require.Equal(t, []string{home + "/lib=libs/a:rw", "/srv/c:ro"}, w.WithArgs())
}

func TestLoadRefusals(t *testing.T) {
	home := setup(t)
	for name, tc := range map[string]struct{ body, want string }{
		"empty file":          {"", "main: is missing"},
		"relative main":       {"main: app", "not a full path"},
		"missing main folder": {"main: ~/gone", "does not exist"},
		"home as main":        {"main: ~/", "home folder or a folder around it"},
		"parent of home":      {"main: " + filepath.Dir(home), "home folder or a folder around it"},
		"bad as":              {"main: ~/app\nas: 'Bad Name'", "as: repo name"},
		"settings as main":    {"main: ~/.config/bubble", "holds bubble's own settings"},
		"around settings":     {"main: ~/.config", "holds bubble's own settings"},
		"inside settings":     {"main: ~/.config/bubble/workspaces", "holds bubble's own settings"},
		"root as main":        {"main: /", "home folder or a folder around it"},
		"second document":     {"main: ~/app\n---\nrepos: [{path: ~/lib}]", "more after the first YAML document"},
		"garbage after ---":   {"main: ~/app\n---\n][", "more after the first YAML document"},
		"unknown field":       {"main: ~/app\nrepo: []", "field repo not found"},
		"relative repo":       {"main: ~/app\nrepos: [{path: ../lib}]", "not a full path"},
		"mode in repo path":   {"main: ~/app\nrepos: [{path: '~/lib:rw'}]", "contains ':' or '='"},
		"bad repo name":       {"main: ~/app\nrepos: [{path: ~/lib, name: 'x:rw'}]", "not allowed"},
		"relative dockerfile": {"main: ~/app\ndockerfile: Dockerfile.dev", "dockerfile: \"Dockerfile.dev\" is not a full path"},
		"relative preset":     {"main: ~/app\npresets: [./p.yaml]", "not a full path"},
	} {
		t.Run(name, func(t *testing.T) {
			write(t, home, "acme", tc.body)
			_, err := Load("acme")
			require.ErrorContains(t, err, tc.want)
			require.NotContains(t, err.Error(), "workspace.")
			require.NotContains(t, err.Error(), "\n")
		})
	}

	_, err := Load("other")
	require.ErrorContains(t, err, "there is no workspace other")
	_, err = Load("../acme")
	require.ErrorContains(t, err, "not allowed")
}

func TestLoadRefusesTwoWorkspacesWithOneMain(t *testing.T) {
	home := setup(t)
	require.NoError(t, os.Symlink(filepath.Join(home, "app"), filepath.Join(home, "link")))
	write(t, home, "acme", "main: ~/app")
	write(t, home, "broken", "main: [")
	_, err := Load("acme")
	require.NoError(t, err, "a broken file of another workspace must not block this one")

	write(t, home, "beta", "main: ~/link")
	_, err = Load("acme")
	require.ErrorContains(t, err, "the same folder as the main of workspace beta")
	require.ErrorContains(t, err, filepath.Join(home, "link"))
}

func TestNamesListsOnlyWorkspaceFiles(t *testing.T) {
	home := setup(t)
	write(t, home, "One", "main: ~/app")
	write(t, home, "two", "main: ~/app")
	write(t, home, "not_a_name", "main: ~/app")
	require.NoError(t, os.WriteFile(filepath.Join(home, ".config", "bubble", "workspaces", "notes.txt"), nil, 0o600))

	names, err := Names()
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"one", "two"}, names, "macOS opens One.yaml for the name one, so it must be listed")
}

func TestFindByMainWithoutWorkspaces(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	names, err := FindByMain("/")
	require.NoError(t, err)
	require.Empty(t, names)
}

func TestNamesBySandbox(t *testing.T) {
	home := setup(t)
	write(t, home, "acme", "main: ~/app")
	write(t, home, "gone", "main: ~/gone")
	write(t, home, "broken", "main: [")
	app, err := naming.NameWithPostfix(filepath.Join(home, "app"))
	require.NoError(t, err)
	gone, err := naming.NameWithPostfix(filepath.Join(home, "gone"))
	require.NoError(t, err)
	require.Equal(t, map[string]string{app: "acme", gone: "gone"}, NamesBySandbox())
}

func TestCheckOutsideSettingsFollowsLinks(t *testing.T) {
	home := setup(t)
	dotfiles := filepath.Join(home, "dotfiles")
	require.NoError(t, os.MkdirAll(filepath.Join(dotfiles, "presets"), 0o755))
	require.NoError(t, CheckOutsideSettings(dotfiles))
	require.NoError(t, os.Symlink(filepath.Join(dotfiles, "presets"), filepath.Join(home, ".config", "bubble", "presets")))
	require.ErrorContains(t, CheckOutsideSettings(dotfiles), "holds bubble's own settings")
	require.NoError(t, CheckOutsideSettings(filepath.Join(home, "app")))
}

func TestCheckOutsideSettingsFollowsLinksBeforeTheFirstRun(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	t.Setenv("HOME", home)
	dotfiles := filepath.Join(home, "dotfiles")
	require.NoError(t, os.MkdirAll(filepath.Join(dotfiles, "config"), 0o755))
	require.NoError(t, os.Symlink(filepath.Join(dotfiles, "config"), filepath.Join(home, ".config")))
	require.ErrorContains(t, CheckOutsideSettings(dotfiles), "holds bubble's own settings")
}
