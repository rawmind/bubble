package workspace

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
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
	require.Equal(t, []string{"claude-code", filepath.Join(home, "mine.yaml")}, w.Presets)
	require.Equal(t, []string{home + "/lib=libs/a:rw", "/srv/c:ro"}, w.WithArgs())
}

func TestLoadRefusals(t *testing.T) {
	home := setup(t)
	for name, tc := range map[string]struct{ body, want string }{
		"empty file":          {"", "main: is missing"},
		"relative main":       {"main: app", "not a full path"},
		"missing main folder": {"main: ~/gone", "no such file"},
		"home as main":        {"main: ~/", "root or home folder"},
		"unknown field":       {"main: ~/app\nrepo: []", "field repo not found"},
		"relative repo":       {"main: ~/app\nrepos: [{path: ../lib}]", "not a full path"},
		"mode in repo path":   {"main: ~/app\nrepos: [{path: '~/lib:rw'}]", "contains ':' or '='"},
		"bad repo name":       {"main: ~/app\nrepos: [{path: ~/lib, name: 'x:rw'}]", "not allowed"},
		"relative preset":     {"main: ~/app\npresets: [./p.yaml]", "not a full path"},
	} {
		t.Run(name, func(t *testing.T) {
			write(t, home, "acme", tc.body)
			_, err := Load("acme")
			require.ErrorContains(t, err, tc.want)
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
	require.ErrorContains(t, err, "workspace beta has the same main folder")
}

func TestFindByMainWithoutWorkspaces(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	names, err := FindByMain("/")
	require.NoError(t, err)
	require.Empty(t, names)
}
