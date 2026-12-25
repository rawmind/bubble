package hostexport

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func tree(names ...string) map[string]TreeEntry {
	m := map[string]TreeEntry{}
	for _, n := range names {
		m[n] = TreeEntry{Mode: ModeFile, ID: "x"}
	}
	return m
}

func TestAliasKeyFoldsWhatAPFSTreatsAsOneName(t *testing.T) {
	pairs := [][2]string{
		{"straße", "STRASSE"},
		{"ﬁle", "file"},
		{"Σ", "σ"},
		{"σ", "ς"},
		{"\u212a", "k"},
		{"caf\u00e9", "cafe\u0301"},
		{"Dir/A.txt", "dir/a.TXT"},
		{"\u13a0", "\uab70"},
		{"\u13f0", "\u13f8"},
	}
	for _, p := range pairs {
		require.Equal(t, aliasKey(p[0]), aliasKey(p[1]), "%q and %q", p[0], p[1])
	}
	require.NotEqual(t, aliasKey("a/b"), aliasKey("a.b"))
	require.NotEqual(t, aliasKey("cafe"), aliasKey("caf\u00e9"))
	require.NotEqual(t, aliasKey("i"), aliasKey("\u0131"), "a dotless i is its own letter")
}

func TestCheckAliasesRefusesTwoNamesForOneHostFile(t *testing.T) {
	t0 := tree("README.md", "src/a.go")
	var ae *AliasError
	require.ErrorAs(t, CheckAliases(tree("README.md", "src/a.go", "readme.md"), t0, []string{"readme.md"}, nil), &ae, "an added name that folds onto a kept one")
	require.ErrorAs(t, CheckAliases(tree("README.md", "src/a.go", "SRC/b.go"), t0, []string{"SRC/b.go"}, nil), &ae, "a new folder that folds onto a kept one")
	require.ErrorAs(t, CheckAliases(tree("README.md", "x.txt", "X.TXT"), t0, []string{"x.txt", "X.TXT"}, nil), &ae, "two added names")
	require.ErrorAs(t, CheckAliases(tree("src/a.go", "readme.md"), t0, []string{"readme.md"}, []string{"README.md"}), &ae, "a case-only rename")
	require.ErrorAs(t, CheckAliases(tree("README.md", "Src"), t0, []string{"Src"}, []string{"src/a.go"}), &ae, "an added file where a folder of the same folded name goes away")
	require.NoError(t, CheckAliases(tree("README.md", "src/a.go", "src/b.go"), t0, []string{"src/b.go"}, nil))
	require.NoError(t, CheckAliases(tree("Readme.md", "SRC/a.go"), tree("Readme.md", "SRC/a.go"), nil, nil), "names already on the host are left alone")
}
