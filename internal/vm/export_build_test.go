package vm

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"bubble/internal/hostexport"
)

func TestOnlyCopiedIgnoredGitignoresAboveACandidateAreRead(t *testing.T) {
	saved := map[string]hostexport.Entry{}
	listed := map[string]hostexport.Entry{}
	for _, name := range []string{".gitignore", "venv/.gitignore", "venv/lib/.gitignore", "other/.gitignore", "src/.gitignore"} {
		e := hostexport.Entry{Kind: 'f', Name: name}
		saved[name], listed[name] = e, e
	}
	listed["venv/lib/new/.gitignore"] = hostexport.Entry{Kind: 'f', Name: "venv/lib/new/.gitignore"}
	t0 := map[string]hostexport.TreeEntry{"src/.gitignore": {Mode: hostexport.ModeFile}}
	plan := hostexport.Plan{
		Listed:         listed,
		New:            []hostexport.Entry{{Kind: 'f', Name: "venv/lib/new/x.py"}, {Kind: 'f', Name: "src/new.go"}},
		IgnoredChanged: []hostexport.Entry{{Kind: 'f', Name: "venv/lib/old.py"}},
	}
	var names []string
	for _, e := range copiedGitignoresAbove(plan, t0, saved) {
		names = append(names, e.Name)
	}
	require.Equal(t, []string{".gitignore", "venv/.gitignore", "venv/lib/.gitignore"}, names)
	require.Empty(t, copiedGitignoresAbove(plan, t0, nil))
}

func TestTheNewListingKeepsCopiedFilesTheHostIgnores(t *testing.T) {
	listing := []listEntry{{kind: 'f', name: "a"}, {kind: 'f', name: ".env"}, {kind: 'f', name: "agent.log"}}
	t1 := map[string]hostexport.TreeEntry{"a": {Mode: hostexport.ModeFile}}
	kept := keptListing(listing, t1, nil, nil, map[string]bool{".env": true})
	require.Equal(t, listing[:2], kept)
}

func TestAnUnreadableGitignoreOnlyMattersAboveAnExportedFile(t *testing.T) {
	rules := []hostexport.Entry{{Kind: 'u', Name: "node_modules/a/.gitignore"}, {Kind: 'u', Name: "src/.gitignore"}}
	require.Empty(t, rulesAbove(rules, []string{"srcs/x", "docs/a"}))
	require.Equal(t, rules[1:], rulesAbove(rules, []string{"src/deep/x"}))
	require.Equal(t, rules[:1], rulesAbove([]hostexport.Entry{rules[0]}, []string{"node_modules/a/.gitignore"}))
}

func TestHugeGitignoresAreRefused(t *testing.T) {
	require.NoError(t, refuseHugeRules(map[string]int64{".gitignore": maxRuleFileBytes}))
	require.ErrorContains(t, refuseHugeRules(map[string]int64{"a/.gitignore": maxRuleFileBytes + 1}), `"a/.gitignore"`)
	many := map[string]int64{}
	for i := range 65 {
		many[fmt.Sprintf("d%d/.gitignore", i)] = maxRuleFileBytes
	}
	require.ErrorContains(t, refuseHugeRules(many), "add up to more than 64 MiB")
}

func TestAFileInPlaceOfAFolderWithAHiddenFileIsNamed(t *testing.T) {
	file := hostexport.TreeEntry{Mode: hostexport.ModeFile}
	require.NoError(t, refuseFileOverFolder(map[string]hostexport.TreeEntry{"conf.d/x": file, "conf": file, "a/b/c": file}))
	err := refuseFileOverFolder(map[string]hostexport.TreeEntry{"conf": file, "conf/sub/x.key": file})
	require.ErrorContains(t, err, `Rename "conf" in the sandbox`)
	require.ErrorContains(t, err, `"conf/sub/x.key"`)
}

func TestAFolderThatChangedDuringTheReadIsNoticed(t *testing.T) {
	origShell, origJail := runShellExec, runJailCommand
	t.Cleanup(func() { runShellExec, runJailCommand = origShell, origJail })
	runShellExec = func(string, ...string) ([]byte, error) { return []byte("bubble-jail: ok"), nil }
	answer := ""
	var asked []byte
	runJailCommand = func(_ string, _ time.Duration, stdin []byte, consume func(io.Reader) error, _ ...string) ([]byte, error) {
		asked = stdin
		return nil, consume(strings.NewReader(answer))
	}
	dir := func(name string, ctime int64) hostexport.Entry {
		return hostexport.Entry{Kind: 'd', Mode: 0o755, Size: 64, Mtime: hostexport.Stamp{Sec: 1}, Ctime: hostexport.Stamp{Sec: ctime}, Name: name}
	}
	listed := map[string]hostexport.Entry{"src": dir("src", 2), "src/a .b": dir("src/a .b", 3)}
	check := func(names ...string) error { return checkParents(testLock(), testJail(), listed, names) }

	require.NoError(t, check("top.txt"))
	require.Nil(t, asked, "nothing to look at")
	answer = "d 755 64 1.0 2.0 ./src\x00d 755 64 1.0 3.0 ./src/a .b\x00end 0\x00"
	require.NoError(t, check("src/a .b/x", "src/y"))
	require.Equal(t, "./src\x00./src/a .b\x00", string(asked))
	for _, bad := range []string{
		"d 755 64 1.0 2.5 ./src\x00end 0\x00",
		"l 777 64 1.0 2.0 ./src\x00end 0\x00",
		"d 755 64 1.0 2.0 ./other\x00end 0\x00",
		"end 123\x00",
		"",
	} {
		answer = bad
		require.ErrorIs(t, check("src/y"), errTreeMoved, "%q", bad)
	}
}

func TestTheFolderCheckWithRealTools(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs GNU find")
	}
	root := realTestDir(t)
	names := []string{"src", "src/a b", "src/a b/new\nline", "-x"}
	for _, n := range names {
		require.NoError(t, os.MkdirAll(filepath.Join(root, n), 0o755))
	}
	run := func(script string, stdin []byte) string {
		cmd := exec.Command("sh", "-c", script)
		cmd.Dir, cmd.Stdin = root, bytes.NewReader(stdin)
		out, err := cmd.Output()
		require.NoError(t, err)
		return string(out)
	}
	entries, err := parseListing(strings.NewReader(run(listScript, nil)), 100, 10_000)
	require.NoError(t, err)
	listed := map[string]hostexport.Entry{}
	var files []string
	for _, e := range entries {
		listed[e.name] = toHostEntry(e)
		files = append(files, e.name+"/file")
	}
	require.Len(t, listed, len(names))
	origShell, origJail := runShellExec, runJailCommand
	t.Cleanup(func() { runShellExec, runJailCommand = origShell, origJail })
	runShellExec = func(string, ...string) ([]byte, error) { return []byte("bubble-jail: ok"), nil }
	runJailCommand = func(_ string, _ time.Duration, stdin []byte, consume func(io.Reader) error, args ...string) ([]byte, error) {
		return nil, consume(strings.NewReader(run(args[len(args)-1], stdin)))
	}
	require.NoError(t, checkParents(testLock(), testJail(), listed, files))
	swap := func(from, to string) {
		require.NoError(t, os.Rename(filepath.Join(root, from), filepath.Join(root, to)))
	}
	time.Sleep(20 * time.Millisecond)
	swap("-x", "aside")
	require.NoError(t, os.Symlink("src", filepath.Join(root, "-x")))
	require.ErrorIs(t, checkParents(testLock(), testJail(), listed, []string{"-x/file"}), errTreeMoved)
	require.NoError(t, os.Remove(filepath.Join(root, "-x")))
	require.ErrorIs(t, checkParents(testLock(), testJail(), listed, []string{"-x/file"}), errTreeMoved)
	swap("aside", "-x")
	require.ErrorIs(t, checkParents(testLock(), testJail(), listed, []string{"-x/file"}), errTreeMoved, "a top folder swapped and put back still shows")
}
