package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
)

func makeGitRepo(t *testing.T, dir string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".git"), 0o755))
	resolved, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)
	return resolved
}

func repoFixture(t *testing.T) (root, home, project string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	home = filepath.Join(root, "home")
	project = makeGitRepo(t, filepath.Join(home, "work", "app"))
	return root, home, project
}

func TestParseWithFlag(t *testing.T) {
	spec, err := parseWithFlag("../lib=acme-lib")
	require.NoError(t, err)
	require.Equal(t, "../lib", spec.path)
	require.Equal(t, "acme-lib", spec.name)

	spec, err = parseWithFlag("~/lib")
	require.NoError(t, err)
	require.Equal(t, "~/lib", spec.path)
	require.Empty(t, spec.name)

	spec, err = parseWithFlag("../lib=acme-lib:rw")
	require.NoError(t, err)
	require.Equal(t, withSpec{raw: "../lib=acme-lib:rw", path: "../lib", name: "acme-lib", setMode: true, writable: true}, spec)

	spec, err = parseWithFlag("../lib:ro")
	require.NoError(t, err)
	require.Equal(t, withSpec{raw: "../lib:ro", path: "../lib", setMode: true}, spec)

	for _, bad := range []string{"a:b", "a=b=c", "a=", "=name", "", ":rw", "a:rw:rw", "a:RW", "a=:ro"} {
		_, err := parseWithFlag(bad)
		require.Error(t, err, bad)
	}
}

func TestResolveReposDefaultsAndNames(t *testing.T) {
	_, home, project := repoFixture(t)
	lib := makeGitRepo(t, filepath.Join(home, "work", "acme", "lib"))
	c := makeGitRepo(t, filepath.Join(home, "shared", "c"))

	repos, err := resolveRepos(project, home, config.Repos{}, []string{"~/work/acme/lib=acme-lib", "../../shared/c=libs/c"}, "")
	require.NoError(t, err)
	require.Equal(t, "app", repos.Main)
	require.Equal(t, []config.Repo{{Name: "acme-lib", Path: lib}, {Name: "libs/c", Path: c}}, repos.Added)

	again, err := resolveRepos(project, home, repos, []string{"~/work/acme/lib"}, "")
	require.NoError(t, err)
	require.Equal(t, repos, again)

	_, err = resolveRepos(project, home, repos, []string{"~/work/acme/lib=other"}, "")
	require.ErrorContains(t, err, "already in this workspace as acme-lib")

	renamed, err := resolveRepos(project, home, repos, nil, "main-app")
	require.NoError(t, err)
	require.Equal(t, "main-app", renamed.Main)
}

func TestResolveReposRefusals(t *testing.T) {
	root, home, project := repoFixture(t)
	lib := makeGitRepo(t, filepath.Join(home, "work", "lib"))
	makeGitRepo(t, filepath.Join(home, "other", "lib"))
	makeGitRepo(t, filepath.Join(home, "work", "Bad Name"))
	makeGitRepo(t, filepath.Join(project, "inner"))
	require.NoError(t, os.MkdirAll(filepath.Join(home, "plain"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(home, "wt"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(home, "wt", ".git"), []byte("gitdir: /elsewhere\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(home, "file"), nil, 0o644))
	require.NoError(t, os.Symlink(lib, filepath.Join(home, "link")))

	cases := map[string]struct {
		withs []string
		as    string
		want  string
	}{
		"missing":         {[]string{"~/nope"}, "", "does not exist"},
		"file":            {[]string{"~/file"}, "", "not a folder"},
		"not git":         {[]string{"~/plain"}, "", "no .git folder"},
		"worktree":        {[]string{"~/wt"}, "", "worktree or submodule"},
		"home":            {[]string{"~"}, "", "root or home"},
		"root":            {[]string{"/"}, "", "root or home"},
		"twice":           {[]string{"~/work/lib", "~/link"}, "", "more than once"},
		"inside project":  {[]string{"inner"}, "", "inside or around it"},
		"the project":     {[]string{"."}, "", "inside or around it"},
		"name clash case": {[]string{"~/work/lib", "~/other/lib=LIB"}, "", "clashes with the repo lib"},
		"prefix clash":    {[]string{"~/work/lib=libs", "~/other/lib=libs/c"}, "", "clashes with the repo libs"},
		"main clash":      {[]string{"~/work/lib=App"}, "", "clashes with this project's name"},
		"bad folder name": {[]string{"~/work/Bad Name"}, "", "=<name>"},
		"bad given name":  {[]string{"~/work/lib=../x"}, "", "not allowed"},
		"bad as":          {nil, "-x", "--as -x"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := resolveRepos(project, home, config.Repos{}, tc.withs, tc.as)
			require.ErrorContains(t, err, tc.want)
		})
	}

	colon := makeGitRepo(t, filepath.Join(root, "a:b"))
	require.NoError(t, os.Symlink(colon, filepath.Join(home, "colon")))
	_, err := resolveRepos(project, home, config.Repos{}, []string{"~/colon=c"}, "")
	require.ErrorContains(t, err, "contains ':' or '='")
}

func TestResolveReposMovedRepoIsRefused(t *testing.T) {
	_, home, project := repoFixture(t)
	stored := config.Repos{Main: "app", Added: []config.Repo{{Name: "lib", Path: filepath.Join(home, "gone")}}}
	_, err := resolveRepos(project, home, stored, nil, "")
	require.ErrorContains(t, err, "repo lib can no longer be copied in")
	require.ErrorContains(t, err, "bubble repo rm lib")
}

func TestResolveReposBadProjectFolderNeedsAs(t *testing.T) {
	_, home, _ := repoFixture(t)
	odd := makeGitRepo(t, filepath.Join(home, ".odd"))
	_, err := resolveRepos(odd, home, config.Repos{}, nil, "")
	require.ErrorContains(t, err, "--as <name>")
	repos, err := resolveRepos(odd, home, config.Repos{}, nil, "odd")
	require.NoError(t, err)
	require.Equal(t, "odd", repos.Main)
}

func TestResolveReposIgnoresCaseLikeMacOS(t *testing.T) {
	_, home, project := repoFixture(t)
	lib := makeGitRepo(t, filepath.Join(home, "Code", "Lib"))
	makeGitRepo(t, filepath.Join(home, ".git"))

	repos, err := resolveRepos(project, home, config.Repos{}, []string{lib + "=a"}, "")
	require.NoError(t, err)

	_, err = resolveRepos(project, home, repos, []string{strings.ToLower(lib) + "=b"}, "")
	if _, statErr := os.Stat(strings.ToLower(lib)); statErr == nil {
		require.ErrorContains(t, err, "already in this workspace as a")
	}

	_, err = resolveRepos(project, home, config.Repos{}, []string{strings.ToUpper(home)}, "")
	if _, statErr := os.Stat(strings.ToUpper(home)); statErr == nil {
		require.ErrorContains(t, err, "root or home")
	}

	if _, statErr := os.Stat(strings.ToLower(lib)); statErr == nil {
		require.True(t, pathsOverlap(filepath.Join(strings.ToLower(lib), "inner"), lib))
		require.True(t, samePath(lib, strings.ToLower(lib)))
	}
	require.False(t, samePath("/no/such/Lib", "/no/such/lib"), "paths that differ in case are the same folder only when the filesystem says so")
	require.False(t, pathsOverlap("/no/such/Lib/x", "/no/such/lib"))
	require.True(t, pathsOverlap("/no/such/lib/x", "/no/such/lib"))
	require.False(t, pathsOverlap("/no/such/libx", "/no/such/lib"))
}

func TestResolveReposRefusesPathsItCannotRecordExactly(t *testing.T) {
	_, home, project := repoFixture(t)
	for _, name := range []string{"ends in space ", "tab\there", "new\nline"} {
		makeGitRepo(t, filepath.Join(home, name))
		_, err := resolveRepos(project, home, config.Repos{}, []string{filepath.Join(home, name) + "=x"}, "")
		require.ErrorContains(t, err, "control character", "%q", name)
	}
}

func TestResolveReposExplainsALinkedGitFolder(t *testing.T) {
	_, home, project := repoFixture(t)
	real := makeGitRepo(t, filepath.Join(home, "real"))
	linked := filepath.Join(home, "linked")
	require.NoError(t, os.MkdirAll(linked, 0o755))
	require.NoError(t, os.Symlink(filepath.Join(real, ".git"), filepath.Join(linked, ".git")))
	_, err := resolveRepos(project, home, config.Repos{}, []string{linked}, "")
	require.ErrorContains(t, err, "link to another folder")
}

func TestSamePathFollowsTheFilesystemNotTheSpelling(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	nfc := filepath.Join(root, "caf\u00e9")
	require.NoError(t, os.MkdirAll(filepath.Join(nfc, "inner"), 0o755))
	nfd := filepath.Join(root, "cafe\u0301")
	if _, err := os.Stat(nfd); err == nil {
		require.True(t, samePath(nfc, nfd))
		require.True(t, pathsOverlap(filepath.Join(nfd, "inner"), nfc))
	}
	firm := "/System/Volumes/Data" + nfc
	if _, err := os.Stat(firm); err == nil {
		require.True(t, samePath(nfc, firm))
		require.True(t, pathsOverlap(firm+"/inner", nfc))
	}
	require.False(t, pathsOverlap(filepath.Join(root, "cafex"), nfc))
}

func TestResolveReposReportsEveryRequestedRepo(t *testing.T) {
	_, home, project := repoFixture(t)
	lib := makeGitRepo(t, filepath.Join(home, "lib"))
	other := makeGitRepo(t, filepath.Join(home, "other"))
	stored := config.Repos{Main: "app", Added: []config.Repo{{Name: "lib", Path: lib}}}
	_, requested, err := resolveReposRequested(project, project, home, stored, []string{"~/lib", "~/other"}, "")
	require.NoError(t, err)
	require.Equal(t, []config.RepoAdd{{Repo: config.Repo{Name: "lib", Path: lib}}, {Repo: config.Repo{Name: "other", Path: other}, SetMode: true}}, requested,
		"a repo named again with --with must be re-added if another command removed it meanwhile")
}

func TestResolveReposModes(t *testing.T) {
	_, home, project := repoFixture(t)
	lib := makeGitRepo(t, filepath.Join(home, "lib"))
	other := makeGitRepo(t, filepath.Join(home, "other"))

	repos, requested, err := resolveReposRequested(project, project, home, config.Repos{}, []string{"~/lib:rw", "~/other"}, "")
	require.NoError(t, err)
	require.Equal(t, []config.Repo{{Name: "lib", Path: lib, Writable: true}, {Name: "other", Path: other}}, repos.Added)
	require.Equal(t, []config.RepoAdd{{Repo: config.Repo{Name: "lib", Path: lib, Writable: true}, SetMode: true}, {Repo: config.Repo{Name: "other", Path: other}, SetMode: true}}, requested)

	kept, requested, err := resolveReposRequested(project, project, home, repos, []string{"~/lib", "~/other"}, "")
	require.NoError(t, err)
	require.Equal(t, repos.Added, kept.Added, "a plain --with on a repo already added must keep its mode")
	require.False(t, requested[0].SetMode)

	switched, requested, err := resolveReposRequested(project, project, home, repos, []string{"~/lib:ro", "~/other:rw"}, "")
	require.NoError(t, err)
	require.Equal(t, []config.Repo{{Name: "lib", Path: lib}, {Name: "other", Path: other, Writable: true}}, switched.Added)
	require.True(t, requested[0].SetMode)
	require.True(t, requested[1].SetMode)
	require.Equal(t, repos.Added[0].Writable, true, "resolving must not change the stored list in place")
}

func TestStatusNamesOnePatchPerWritableRepo(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg, err := config.New("bubble-app-0000000000000000")
	require.NoError(t, err)
	require.Nil(t, statusPatchFiles(cfg))

	require.NoError(t, config.WriteRepos(cfg, config.Repos{Main: "app", Added: []config.Repo{{Name: "c", Path: "/src/c"}}}))
	require.Nil(t, statusPatchFiles(cfg), "with only the main repo writable, export still writes changes.patch")

	require.NoError(t, config.WriteRepos(cfg, config.Repos{Main: "app", Added: []config.Repo{{Name: "libs/b", Path: "/src/b", Writable: true}, {Name: "c", Path: "/src/c"}}}))
	require.Equal(t, []string{cfg.RepoPatchFilePath("app"), filepath.Join(cfg.OutputDir(), "libs+b.patch")}, statusPatchFiles(cfg))
}
