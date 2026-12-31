package workspace

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCreateWritesAFileThatLoadsAgain(t *testing.T) {
	home := setup(t)
	want := Workspace{
		Name: "acme", Main: filepath.Join(home, "app"), As: "team/app", Shared: true,
		Dockerfile: "/opt/my files/Dockerfile", Presets: []string{"claude-code", filepath.Join(home, "p", "x.yaml")},
		Repos: []Repo{{Path: filepath.Join(home, "lib")}, {Path: "", Name: "true", Writable: true}},
		Allow: []string{"github.com", "*.npmjs.org"},
	}
	want.Repos[1].Path = "/src/#odd 'one'"
	file, content, err := Create(want)
	require.NoError(t, err)
	require.Equal(t, filepath.Join(home, ".config", "bubble", "workspaces", "acme.yaml"), file)
	onDisk, err := os.ReadFile(file)
	require.NoError(t, err)
	require.Equal(t, string(content), string(onDisk))
	require.Contains(t, string(content), "main: ~/app\n")
	info, err := os.Stat(file)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	got, err := Load("acme")
	require.NoError(t, err)
	require.Empty(t, got.differsFrom(want), "%+v", got)
	require.True(t, got.LimitSites)
}

func TestCreateMakesThePrivateFolder(t *testing.T) {
	home := setup(t)
	dir := filepath.Join(home, ".config", "bubble", "workspaces")
	require.NoError(t, os.Remove(dir))
	_, content, err := Create(Workspace{Name: "acme", Main: filepath.Join(home, "app")})
	require.NoError(t, err)
	require.Equal(t, "main: ~/app\n", string(content))
	info, err := os.Stat(dir)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm())
}

func TestCreateRefusesAndLeavesNothingBehind(t *testing.T) {
	home := setup(t)
	require.NoError(t, os.Mkdir(filepath.Join(home, "lib"), 0o755))
	write(t, home, "taken", "main: ~/app # mine\n")
	write(t, home, "broken", "nonsense: [\n")
	dir := filepath.Join(home, ".config", "bubble", "workspaces")
	require.NoError(t, os.Symlink("/nowhere", filepath.Join(dir, "link.yaml")))
	lib := filepath.Join(home, "lib")
	for name, tc := range map[string]struct {
		w    Workspace
		want string
	}{
		"existing name":   {Workspace{Name: "taken", Main: lib}, "already exists"},
		"broken file":     {Workspace{Name: "broken", Main: lib}, "already exists"},
		"dangling link":   {Workspace{Name: "link", Main: lib}, "already exists"},
		"used main":       {Workspace{Name: "new", Main: filepath.Join(home, "app")}, "already the main folder of workspace taken"},
		"bad name":        {Workspace{Name: "../x", Main: lib}, "is not allowed"},
		"home":            {Workspace{Name: "new", Main: home}, "is your home folder"},
		"missing main":    {Workspace{Name: "new", Main: filepath.Join(home, "no")}, "does not exist"},
		"settings":        {Workspace{Name: "new", Main: dir}, "holds bubble's own settings"},
		"bad repo name":   {Workspace{Name: "new", Main: lib, Repos: []Repo{{Path: "/x", Name: "../y"}}}, "is not allowed"},
		"relative path":   {Workspace{Name: "new", Main: lib, Dockerfile: "Dockerfile"}, "is not a full path"},
		"unclean path":    {Workspace{Name: "new", Main: lib, Dockerfile: "/a/../b"}, "dockerfile would not read back"},
		"address as site": {Workspace{Name: "new", Main: lib, Allow: []string{"https://x.org"}}, "is not a site name"},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := Create(tc.w)
			require.ErrorContains(t, err, tc.want)
		})
	}
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 3)
	kept, err := os.ReadFile(filepath.Join(dir, "taken.yaml"))
	require.NoError(t, err)
	require.Equal(t, "main: ~/app # mine\n", string(kept))
}

func TestWriteNewNeverReplacesAFile(t *testing.T) {
	t.Cleanup(func() { linkFile = os.Link })
	for name, link := range map[string]func(string, string) error{
		"links":    os.Link,
		"no links": func(string, string) error { return syscall.EPERM },
	} {
		t.Run(name, func(t *testing.T) {
			linkFile = link
			dir := t.TempDir()
			file := filepath.Join(dir, "x.yaml")
			require.NoError(t, writeNew(file, []byte("first")))
			require.ErrorIs(t, writeNew(file, []byte("second")), errFileExists)
			got, err := os.ReadFile(file)
			require.NoError(t, err)
			require.Equal(t, "first", string(got))
			info, err := os.Stat(file)
			require.NoError(t, err)
			require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
			entries, err := os.ReadDir(dir)
			require.NoError(t, err)
			require.Len(t, entries, 1)
		})
	}
}

func TestCreateNamesABrokenSettingsFolder(t *testing.T) {
	home := setup(t)
	dir := filepath.Join(home, ".config", "bubble", "workspaces")
	require.NoError(t, os.Remove(dir))
	require.NoError(t, os.Symlink("/nowhere/at/all", dir))
	_, _, err := Create(Workspace{Name: "acme", Main: filepath.Join(home, "app")})
	require.ErrorContains(t, err, "could not write workspace acme")
	require.NotContains(t, err.Error(), "already exists (")
}
