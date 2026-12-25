package preset

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

const copyPresetYAML = `name: keys
mounts:
  - path: .ssh
    kind: dir
    mode: "0700"
copy:
  - from: ~/.ssh/one
    to: .ssh/one
  - from: ~/.ssh/two
    to: .ssh/renamed
`

func copyTestDirs(t *testing.T) (home, user, project string) {
	t.Helper()
	home, user, project = t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	orig := UserPresetDir
	t.Cleanup(func() { UserPresetDir = orig })
	UserPresetDir = func() string { return user }
	require.NoError(t, os.Mkdir(filepath.Join(home, ".ssh"), 0o700))
	return home, user, project
}

func writeIn(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	return p
}

func TestAUserPresetCopiesHostFiles(t *testing.T) {
	home, user, project := copyTestDirs(t)
	file := writeIn(t, user, "keys.yaml", copyPresetYAML)
	writeIn(t, home, ".ssh/one", "first")
	writeIn(t, home, ".ssh/two", "second\n")
	for _, arg := range []string{"keys", file} {
		presets, err := Resolve(project, []string{arg})
		require.NoError(t, err)
		files, err := HostFiles(presets)
		require.NoError(t, err)
		require.Equal(t, []HostFile{
			{Preset: "keys", From: "~/.ssh/one", To: ".ssh/one", Data: []byte("first")},
			{Preset: "keys", From: "~/.ssh/two", To: ".ssh/renamed", Data: []byte("second\n")},
		}, files)
	}
	presets, err := Resolve(user, []string{"keys"})
	require.NoError(t, err)
	_, err = HostFiles(presets)
	require.NoError(t, err, "running bubble from the user preset folder")
}

func TestAPresetOutsideTheUserFolderMayNotCopyHostFiles(t *testing.T) {
	_, user, project := copyTestDirs(t)
	writeIn(t, project, "keys.yaml", copyPresetYAML)
	require.NoError(t, os.Mkdir(filepath.Join(user, "nested"), 0o755))
	writeIn(t, filepath.Join(user, "nested"), "keys.yaml", copyPresetYAML)
	require.NoError(t, os.Symlink(filepath.Join(project, "keys.yaml"), filepath.Join(project, "link.yaml")))
	for _, arg := range []string{"keys", "./keys.yaml", "./link.yaml", filepath.Join(project, "keys.yaml"), filepath.Join(user, "nested/keys.yaml")} {
		_, err := Resolve(project, []string{arg})
		require.ErrorContains(t, err, "Only built-in presets and those in", arg)
	}
	found := false
	for _, row := range List(project) {
		if row.Name == "keys" {
			found = true
			require.Equal(t, StatusInvalid, row.Status)
			require.Contains(t, row.Problem, "copy:")
		}
	}
	require.True(t, found)

	UserPresetDir = func() string { return "" }
	_, err := Resolve(project, []string{"./keys.yaml"})
	require.ErrorContains(t, err, "Only built-in presets and those in")
}

func TestAProjectPresetCannotTakeTheNameOfACopyingUserPreset(t *testing.T) {
	_, user, project := copyTestDirs(t)
	writeIn(t, user, "keys.yaml", copyPresetYAML)
	writeIn(t, project, "keys.yaml", strings.ReplaceAll(copyPresetYAML, "~/.ssh/one", "~/.ssh/id_ed25519"))
	_, err := Resolve(project, []string{"keys"})
	require.ErrorContains(t, err, "may not replace one of your presets")
}

func TestAPresetThatNoLoaderAllowedCopiesNothing(t *testing.T) {
	home, _, _ := copyTestDirs(t)
	writeIn(t, home, ".ssh/one", "first")
	writeIn(t, home, ".ssh/two", "second")
	p, err := Decode([]byte(copyPresetYAML), "keys")
	require.NoError(t, err)
	_, err = HostFiles([]Preset{p})
	require.ErrorContains(t, err, "may not copy")
}

func TestEveryHostFileThatCannotBeReadIsNamed(t *testing.T) {
	home, user, project := copyTestDirs(t)
	writeIn(t, user, "keys.yaml", copyPresetYAML)
	presets, err := Resolve(project, []string{"keys"})
	require.NoError(t, err, "the files are checked when a sandbox starts, not when a preset is listed")

	_, err = HostFiles(presets)
	require.ErrorContains(t, err, `"~/.ssh/one": the file does not exist`)
	require.ErrorContains(t, err, `"~/.ssh/two": the file does not exist`)
	require.ErrorContains(t, err, "was not started")

	writeIn(t, home, ".ssh/one", "first")
	two := filepath.Join(home, ".ssh/two")
	cases := map[string]func(){
		"not a regular file": func() { require.NoError(t, os.Mkdir(two, 0o755)) },
		"is not a regular":   func() { require.NoError(t, syscall.Mkfifo(two, 0o600)) },
		"larger than 1 MiB":  func() { writeIn(t, home, ".ssh/two", strings.Repeat("x", MaxCopySize+1)) },
		"does not exist":     func() { require.NoError(t, os.Symlink("gone", two)) },
	}
	for want, create := range cases {
		require.NoError(t, os.RemoveAll(two))
		create()
		_, err = HostFiles(presets)
		require.ErrorContains(t, err, want)
		require.NotContains(t, err.Error(), "ssh/one")
	}

	require.NoError(t, os.RemoveAll(two))
	writeIn(t, home, "elsewhere", "linked")
	require.NoError(t, os.Symlink(filepath.Join(home, "elsewhere"), two))
	files, err := HostFiles(presets)
	require.NoError(t, err)
	require.Equal(t, "linked", string(files[1].Data))
}

func TestCopyEntriesAreValidated(t *testing.T) {
	_, user, _ := copyTestDirs(t)
	cases := map[string]struct{ from, to, want string }{
		"no source":        {"", ".ssh/a", "from: is missing"},
		"relative source":  {"keys/a", ".ssh/a", "must start with ~/ or /"},
		"other user":       {"~bob/a", ".ssh/a", "must start with ~/ or /"},
		"no target":        {"~/a", "", "is empty"},
		"absolute target":  {"~/a", "/etc/passwd", "is absolute"},
		"escaping target":  {"~/a", ".ssh/../../a", "would escape"},
		"outside a mount":  {"~/a", ".config/a", "directly inside a folder"},
		"below a mount":    {"~/a", ".ssh/deep/a", "directly inside a folder"},
		"the mount itself": {"~/a", ".ssh", "directly inside a folder"},
		"a quote":          {"~/a", ".ssh/a'b", "outside the allowed set"},
		"in a file mount":  {"~/a", ".netrc/a", "directly inside a folder"},
		"a file mount":     {"~/a", ".ssh/config", "already declared"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			doc := "name: keys\nmounts:\n  - {path: .ssh, kind: dir, mode: \"0700\"}\n  - {path: .netrc, kind: file, mode: \"0600\"}\n  - {path: .ssh/config, kind: file, mode: \"0600\"}\ncopy:\n  - {from: \"" + c.from + "\", to: \"" + c.to + "\"}\n"
			_, err := LoadFile(writeIn(t, user, "keys.yaml", doc))
			require.ErrorContains(t, err, c.want)
		})
	}
	_, err := LoadFile(writeIn(t, user, "keys.yaml", strings.ReplaceAll(copyPresetYAML, ".ssh/renamed", ".ssh//one")))
	require.ErrorContains(t, err, "already declared")
}

func TestTheBuiltinGitHubPresetCopiesOnlyItsOwnFiles(t *testing.T) {
	home, _, project := copyTestDirs(t)
	presets, err := Resolve(project, []string{"github-ssh"})
	require.NoError(t, err)
	_, err = HostFiles(presets)
	require.ErrorContains(t, err, "bubble-sandbox_auth")
	require.ErrorContains(t, err, "bubble-sandbox_identity")

	for _, name := range []string{"auth", "signing", "identity"} {
		writeIn(t, home, ".ssh/bubble-sandbox_"+name, name)
	}
	files, err := HostFiles(presets)
	require.NoError(t, err)
	require.Len(t, files, 3)
	for _, f := range files {
		require.True(t, strings.HasPrefix(f.From, "~/.ssh/bubble-sandbox_"), f.From)
	}

	writeIn(t, project, "github-ssh.yaml", strings.ReplaceAll(copyPresetYAML, "name: keys", "name: github-ssh"))
	_, err = Resolve(project, []string{"github-ssh"})
	require.ErrorContains(t, err, "may not replace")
	_, err = Resolve(project, []string{"./github-ssh.yaml"})
	require.ErrorContains(t, err, "Only built-in presets")
}

func TestOnlyTheseBuiltinsCopyHostFiles(t *testing.T) {
	got := map[string][]string{}
	for _, name := range BuiltinNames() {
		p, err := LoadBuiltin(name)
		require.NoError(t, err)
		for _, c := range p.Copy {
			got[name] = append(got[name], c.From)
		}
	}
	require.Equal(t, map[string][]string{
		"github-cli": {"~/.config/bubble/gh/hosts.yml"},
		"github-ssh": {"~/.ssh/bubble-sandbox_auth", "~/.ssh/bubble-sandbox_signing", "~/.ssh/bubble-sandbox_identity"},
	}, got)
}

func TestTheGitHubPresetTrustsOnlyGitHubsPublishedKey(t *testing.T) {
	p, err := LoadBuiltin("github-ssh")
	require.NoError(t, err)
	for _, want := range []string{
		"echo 'github.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl' > ~/.github_known_hosts",
		"-o IdentitiesOnly=yes", "-o StrictHostKeyChecking=yes", "-o UserKnownHostsFile=~/.github_known_hosts",
	} {
		require.Contains(t, p.Install, want)
	}
}
