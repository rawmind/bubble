package hostexport

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCheckHostRefusesWhatWouldTouchUncopiedHostFiles(t *testing.T) {
	f := newFixture(t, map[string]string{"src/a.go": "a\n", "keep.txt": "k\n"})
	put(t, f.host, ".env", "SECRET=1\n")
	put(t, f.host, "secret/key", "k\n")
	require.NoError(t, os.Symlink("/etc", filepath.Join(f.host, "linkdir")))
	t0 := f.t0()
	dirs := map[string]struct{}{"src": {}}
	cases := map[string]Change{
		"a new file where a hidden one exists":       {'A', ".env"},
		"a new file in another letter case":          {'A', ".ENV"},
		"a new file inside a folder that was hidden": {'A', "secret/new"},
		"a new file through a symlink":               {'A', "linkdir/x"},
		"a path through a file":                      {'A', "keep.txt/x"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := os.Lstat(filepath.Join(f.host, ".ENV")); err != nil && c.Name == ".ENV" {
				t.Skip("needs a case-insensitive file system")
			}
			var hc *HostCheckError
			err := CheckHost(f.host, dirs, t0, []Change{c})
			require.ErrorAs(t, err, &hc)
		})
	}
	require.NoError(t, CheckHost(f.host, dirs, t0, []Change{{'A', "src/new.go"}, {'A', "brand/new/dir.txt"}, {'M', "src/a.go"}, {'D', "keep.txt"}}))
	require.ErrorContains(t, CheckHost(f.host, dirs, t0, []Change{{'M', "never-copied"}}), "never copied in")
	long := strings.Repeat("d/", 600) + "f"
	require.ErrorContains(t, CheckHost(f.host, dirs, t0, []Change{{'A', long}}), "longer than")
}

func TestDeletionGuardNamesWhatGitCannotRestore(t *testing.T) {
	f := newFixture(t, map[string]string{"clean.txt": "c\n", "edited.txt": "e\n", "staged.txt": "s\n", "exec.sh": "x\n"})
	put(t, f.host, "untracked.txt", "u\n")
	put(t, f.host, "edited.txt", "changed\n")
	put(t, f.host, "staged.txt", "new\n")
	git(t, f.host, "add", "staged.txt")
	put(t, f.host, "staged.txt", "s\n")
	require.NoError(t, os.Chmod(filepath.Join(f.host, "exec.sh"), 0o755))
	got, err := DeletionGuard(f.host, "sha1", true, []string{"clean.txt", "edited.txt", "staged.txt", "untracked.txt", "exec.sh", "already-gone.txt"})
	require.NoError(t, err)
	require.Equal(t, []Unrecoverable{
		{Name: "edited.txt", State: StateUncommitted},
		{Name: "exec.sh", State: StateUncommitted},
		{Name: "staged.txt", State: StateUncommitted},
		{Name: "untracked.txt", State: StateUntracked},
	}, got)
	none, err := DeletionGuard(f.host, "sha1", false, []string{"clean.txt"})
	require.NoError(t, err)
	require.Equal(t, []Unrecoverable{{Name: "clean.txt", State: StateNoRepo}}, none)
}

func TestDeletionGuardInARepoWithoutCommits(t *testing.T) {
	host := realDir(t)
	git(t, host, "init", "-q")
	put(t, host, "a", "1")
	got, err := DeletionGuard(host, "sha1", true, []string{"a"})
	require.NoError(t, err)
	require.Equal(t, []Unrecoverable{{Name: "a", State: StateUntracked}}, got)
}

func TestHostStateTellsOldFromNew(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "old\n"})
	before := f.t0()["a.txt"]
	after := TreeEntry{Mode: ModeFile, ID: BlobID("sha1", []byte("new\n"))}
	require.Equal(t, "old", HostState(f.host, "sha1", "a.txt", &before, &after))
	put(t, f.host, "a.txt", "new\n")
	require.Equal(t, "new", HostState(f.host, "sha1", "a.txt", &before, &after))
	put(t, f.host, "a.txt", "other\n")
	require.Equal(t, "other", HostState(f.host, "sha1", "a.txt", &before, &after))
	require.Equal(t, "new", HostState(f.host, "sha1", "gone", &before, nil))
	require.Equal(t, "old", HostState(f.host, "sha1", "added", nil, &after))
}

func TestHostCheckTakesAnAddedFileTheHostAlreadyHoldsAsLanded(t *testing.T) {
	f := newFixture(t, map[string]string{"src/a.go": "package a\n"})
	put(t, f.host, "docs/new.md", "# new\n")
	put(t, f.host, "src/extra.go", "package extra\n")
	entry := func(content string) TreeEntry {
		return TreeEntry{Mode: ModeFile, ID: BlobID(f.rec.ObjectFormat, []byte(content))}
	}
	check := HostCheck{
		RepoDir:    f.host,
		Format:     f.rec.ObjectFormat,
		CopiedDirs: map[string]struct{}{"src": {}},
		T0:         f.t0(),
		T1:         map[string]TreeEntry{"docs/new.md": entry("# new\n"), "src/extra.go": entry("package extra\n"), "docs/other.md": entry("o\n")},
	}
	add := func(name string) []Change { return []Change{{Status: 'A', Name: name}} }
	require.NoError(t, check.Check(add("docs/new.md")), "the folder came with the file")
	require.NoError(t, check.Check(add("src/extra.go")))
	require.Error(t, check.Check(add("docs/other.md")), "a file the host lacks still cannot go into a folder that was not copied")

	check.T1["src/extra.go"] = entry("package different\n")
	err := check.Check(add("src/extra.go"))
	require.ErrorContains(t, err, "bubble run --sync")
	require.ErrorContains(t, err, "bubble reset")
	check.T1["src/extra.go"] = TreeEntry{Mode: ModeExec, ID: BlobID(f.rec.ObjectFormat, []byte("package extra\n"))}
	require.Error(t, check.Check(add("src/extra.go")), "the mode counts")

	check.T1["src/extra.go"] = entry("package extra\n")
	check.Hidden = func(name string) bool { return name == "src/extra.go" }
	require.Error(t, check.Check(add("src/extra.go")), "a path the rules hide is never compared with the host file")
	check.Hidden = nil

	check.T1["src/EXTRA.go"] = entry("package extra\n")
	if _, err := os.Lstat(filepath.Join(f.host, "src/EXTRA.go")); err == nil {
		require.Error(t, check.Check(add("src/EXTRA.go")), "another spelling of a host file is not that file")
	}

	require.NoError(t, os.Remove(filepath.Join(f.host, "docs/new.md")))
	require.NoError(t, os.Remove(filepath.Join(f.host, "docs")))
	outside := realDir(t)
	put(t, outside, "new.md", "# new\n")
	require.NoError(t, os.Symlink(outside, filepath.Join(f.host, "docs")))
	require.ErrorContains(t, check.Check(add("docs/new.md")), "not a folder", "a symlinked folder is refused before any file in it is read")
}

func TestHostCheckTakesAPathThePatchTurnsBetweenFileAndFolder(t *testing.T) {
	f := newFixture(t, map[string]string{"README.md": "r\n", "src/a.go": "a\n", "src/b/c.go": "c\n", "keep.txt": "k\n"})
	check := HostCheck{
		RepoDir:    f.host,
		Format:     f.rec.ObjectFormat,
		CopiedDirs: map[string]struct{}{"src": {}, "src/b": {}},
		T0:         f.t0(),
	}
	require.NoError(t, check.Check([]Change{{'D', "README.md"}, {'A', "README.md/x.txt"}}), "a file the patch deletes may become a folder")
	require.Error(t, check.Check([]Change{{'A', "keep.txt/x"}}), "a file the patch keeps is still in the way")

	put(t, f.host, "README.md", "changed on the host\n")
	require.ErrorContains(t, check.Check([]Change{{'D', "README.md"}, {'A', "README.md/x.txt"}}), "not a folder", "a host file that is not the copied one is not replaced")

	whole := []Change{{'D', "src/a.go"}, {'D', "src/b/c.go"}, {'A', "src"}}
	require.NoError(t, check.Check(whole), "a folder the patch empties may become a file")
	require.ErrorContains(t, check.Check([]Change{{'D', "src/a.go"}, {'A', "src"}}), `"src/b/c.go"`, "a folder the patch leaves files in is still in the way")

	put(t, f.host, "src/b/untracked.go", "u\n")
	require.ErrorContains(t, check.Check(whole), `"src/b/untracked.go"`, "a host file that was never copied is never deleted")
	require.NoError(t, os.Remove(filepath.Join(f.host, "src/b/untracked.go")))

	require.NoError(t, os.Symlink("/etc", filepath.Join(f.host, "src/b/link")))
	require.ErrorContains(t, check.Check(whole), `"src/b/link"`, "a symlink inside is not followed and still counts")
	require.NoError(t, os.Remove(filepath.Join(f.host, "src/b/link")))

	put(t, f.host, "other/x", "x\n")
	require.Error(t, check.Check([]Change{{'A', "other"}}), "a folder that was not copied is never replaced")
}

func TestHostCheckRefusesNamesTheDiskCannotStore(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "a\n"})
	check := HostCheck{RepoDir: f.host, T0: f.t0()}
	require.NoError(t, check.Check([]Change{{'A', "caf\u00e9/\u65e5\u672c.txt"}, {'A', "cafe\u0301.txt"}}))
	for _, name := range []string{"bad\xff", "new/bad\xff\x1b[31m/x"} {
		err := check.Check([]Change{{'M', "a.txt"}, {'A', name}})
		if os.WriteFile(filepath.Join(realDir(t), "bad\xff"), nil, 0o600) == nil {
			require.NoError(t, err)
			continue
		}
		var hc *HostCheckError
		require.ErrorAs(t, err, &hc, "%q", name)
		require.ErrorContains(t, err, "a name this Mac cannot store")
		require.NotContains(t, err.Error(), "\x1b")
	}
}

func TestHostCheckErrorsAreShortAndPlain(t *testing.T) {
	f := newFixture(t, map[string]string{"src/a.go": "a\n"})
	check := HostCheck{RepoDir: f.host, CopiedDirs: map[string]struct{}{"src": {}}, T0: f.t0()}
	err := check.Check([]Change{{'A', "src/" + strings.Repeat("\x1b", 300)}})
	require.ErrorContains(t, err, "could not be checked on the host: file name too long")
	require.NotContains(t, err.Error(), "\x1b")

	put(t, f.host, "src/.DS_Store", "")
	err = check.Check([]Change{{'D', "src/a.go"}, {'A', "src"}})
	require.ErrorContains(t, err, `"src/.DS_Store", which the patch does not delete. Move it out of that folder on the host`)

	put(t, f.host, ".gitattributes", "*.w filter=\x1b[31mred\n")
	require.NotContains(t, AttributeHint(f.host, []string{"q.w"}), "\x1b")
}

func TestHostNamesDoesNotLookThroughALink(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "real"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "real", "x"), nil, 0o644))
	require.NoError(t, os.Symlink("real", filepath.Join(root, "link")))
	host := NewHostNames(root)
	require.True(t, host.Has("real/x"))
	require.True(t, host.Has("link"))
	require.False(t, host.Has("link/x"))
	require.False(t, host.Has("Real/x"))
}
