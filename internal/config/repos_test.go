package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidRepoName(t *testing.T) {
	for _, ok := range []string{"app", "acme-lib", "libs/c", "a/b/c", "v1.2_x", "A9"} {
		require.NoError(t, ValidRepoName(ok), ok)
	}
	for _, bad := range []string{"", ".", "..", "-x", ".hidden", "a/../b", "a//b", "a/", "/a", "a b", "a:b", "a=b", "a/b/c/d", "x\ny", string(make([]byte, 65))} {
		require.Error(t, ValidRepoName(bad), "%q", bad)
	}
	long := "a"
	for len(long) < 64 {
		long += "b"
	}
	require.NoError(t, ValidRepoName(long))
	require.Error(t, ValidRepoName(long+"c"))
}

func TestRepoNamesClash(t *testing.T) {
	require.True(t, RepoNamesClash("lib", "LIB"))
	require.True(t, RepoNamesClash("libs", "libs/c"))
	require.True(t, RepoNamesClash("Libs/c", "libs"))
	require.False(t, RepoNamesClash("libs", "libsx"))
	require.False(t, RepoNamesClash("libs/c", "libs/d"))
}

func TestReposRoundTripAndValidation(t *testing.T) {
	c := Config{SandboxDir: filepath.Join(t.TempDir(), "sb")}
	_, has, err := ReadRepos(c)
	require.NoError(t, err)
	require.False(t, has)

	want := Repos{Main: "app", Added: []Repo{{Name: "lib", Path: "/src/lib"}}}
	require.NoError(t, WriteRepos(c, want))
	got, has, err := ReadRepos(c)
	require.NoError(t, err)
	require.True(t, has)
	require.Equal(t, want, got)

	require.Error(t, WriteRepos(c, Repos{Main: "app", Added: []Repo{{Name: "APP", Path: "/x"}}}))
	require.Error(t, WriteRepos(c, Repos{Main: "app", Added: []Repo{{Name: "lib", Path: "rel"}}}))

	require.NoError(t, os.WriteFile(c.ReposFilePath(), []byte(`{"main":"app","added":[{"name":"../x","path":"/x"}]}`), 0o644))
	_, _, err = ReadRepos(c)
	require.Error(t, err)
}
