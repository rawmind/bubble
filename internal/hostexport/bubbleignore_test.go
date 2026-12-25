package hostexport

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

var ignoreSamplePaths = []string{
	"top.txt", "sub/top.txt", "a.log", "sub/b.log", "keep.log", "sub/keep.log",
	"secret/x", "sub/secret/y", "secretfile", "build/a/gen", "build/a/b/gen", "build/gen", "other/build/a/gen", "q/r/s.txt",
	"docs/a.md", "docs/sub/b.md", "abc", "aXc", "sub/abc", "ax", "bx", "cx",
	"node_modules/p/index.js", "sub/node_modules/q.js", "x/tmp/y", "tmp/z", "deep/dir/f", "deep/dirx/f",
	"sp ace/f", "brack[1]", "star*file",
	"file[z-a].txt", "filez.txt", "d1", "dx", "sub/d7", "U1", "f-", "fa", "fb", "f]", "n1x", "nax", "qa", "pa", "p1",
}

var ignoreSampleRules = []string{
	"*.log", "!keep.log", "secret/", "/top.txt", "build/**/gen", "docs/*.md", "a?c", "[ab]x",
	"node_modules", "**/tmp", "deep/dir/", "sp ace", "brack\\[1]", "r/s.txt",
	"file[z-a].txt", "d[[:digit:]]", "[[:upper:]]1", "f[a\\-c]", "f[]]", "n[^[:digit:]]x", "q[[:bogus:]]", "p[a-[:digit:]]",
}

func TestRuleSetHides(t *testing.T) {
	rs := NewRuleSet(ignoreSampleRules)
	hidden := map[string]bool{}
	for _, p := range ignoreSamplePaths {
		hidden[p] = rs.Hides(p)
	}
	want := map[string]bool{
		"top.txt": true, "sub/top.txt": false, "a.log": true, "sub/b.log": true, "keep.log": false, "sub/keep.log": false,
		"secret/x": true, "sub/secret/y": true, "secretfile": false, "build/a/gen": true, "build/a/b/gen": true,
		"docs/a.md": true, "docs/sub/b.md": false, "abc": true, "aXc": true, "sub/abc": true, "ax": true, "bx": true, "cx": false,
		"node_modules/p/index.js": true, "sub/node_modules/q.js": true, "x/tmp/y": true, "tmp/z": false, "other/build/a/gen": false, "build/gen": false,
		"deep/dir/f": true, "deep/dirx/f": false, "sp ace/f": true, "brack[1]": true, "star*file": false, "q/r/s.txt": true,
		"file[z-a].txt": false, "filez.txt": false, "d1": true, "dx": false, "sub/d7": true, "U1": true,
		"f-": true, "fa": true, "fb": false, "f]": true, "n1x": false, "nax": true, "qa": false, "pa": false, "p1": false,
	}
	for p, w := range want {
		require.Equal(t, w, hidden[p], "%s", p)
	}
	require.False(t, rs.Hides("u1"))
	require.False(t, NewRuleSet(nil).Hides("anything"))
	require.True(t, NewRuleSet(nil).Empty())
}

func TestRuleSetAgreesWithTheHostRsync(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("bubble follows the rsync that comes with macOS")
	}
	rsync, err := exec.LookPath("rsync")
	if err != nil {
		t.Skip("no rsync on this host")
	}
	src := t.TempDir()
	for _, p := range ignoreSamplePaths {
		full := filepath.Join(src, p)
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte("x"), 0o644))
	}
	var args []string
	var includes, excludes []string
	for _, r := range ignoreSampleRules {
		if rest, ok := strings.CutPrefix(r, "!"); ok {
			includes = append(includes, "--include", rest)
		} else {
			excludes = append(excludes, "--exclude", r)
		}
	}
	args = append(append(append([]string{"-a", "-n", "--out-format=%n"}, includes...), excludes...), src+"/", t.TempDir()+"/")
	out, err := exec.Command(rsync, args...).CombinedOutput()
	require.NoError(t, err, string(out))
	sent := map[string]bool{}
	for _, line := range strings.Split(string(out), "\n") {
		sent[strings.TrimPrefix(line, "./")] = true
	}
	rs := NewRuleSet(ignoreSampleRules)
	for _, p := range ignoreSamplePaths {
		require.Equal(t, !sent[p], rs.Hides(p), "bubble and %s disagree on %s", rsync, p)
	}
}

func TestSameRulesIgnoresCommentsAndBlankLines(t *testing.T) {
	require.True(t, SameRules([]string{"a", "b"}, []string{"a", "", "# note", "b"}))
	require.False(t, SameRules([]string{"a", "b"}, []string{"b", "a"}))
	require.False(t, SameRules([]string{"a"}, []string{"a", "b"}))
}

func TestARuleRsyncCannotReadHidesNothing(t *testing.T) {
	for _, rule := range []string{"file[z-a].txt", "q[[:bogus:]]", "p[a-[:digit:]]", "!file[z-a].txt"} {
		rs := NewRuleSet([]string{rule})
		require.True(t, rs.Empty(), "%s", rule)
		require.False(t, rs.Hides("file[z-a].txt"), "%s", rule)
	}
	require.True(t, NewRuleSet([]string{"open[bracket"}).Hides("open[bracket"), "an unclosed bracket is a plain character")
}
