package vm

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

const gnuToolsEnv = "BUBBLE_TEST_GNU_BIN"

func realToolsHarness(t *testing.T) *exportHarness {
	t.Helper()
	dirs := os.Getenv(gnuToolsEnv)
	required := dirs != ""
	if !required {
		dirs = "/opt/homebrew/opt/gnu-tar/libexec/gnubin:/opt/homebrew/opt/findutils/libexec/gnubin"
	}
	for _, tool := range []string{"tar", "find", "xargs"} {
		found := false
		for _, dir := range filepath.SplitList(dirs) {
			if _, err := os.Stat(filepath.Join(dir, tool)); err == nil {
				found = true
			}
		}
		if !found && required {
			t.Fatalf("%s=%s has no %s", gnuToolsEnv, dirs, tool)
		}
		if !found {
			t.Skip("needs GNU tar and findutils: brew install gnu-tar findutils")
		}
	}
	h := basicHarness(t)
	h.gnuPath = dirs
	h.copyIn()
	return h
}

func lock000(t *testing.T, dir, name string) {
	t.Helper()
	p := filepath.Join(dir, name)
	require.NoError(t, os.Chmod(p, 0))
	t.Cleanup(func() { _ = os.Chmod(p, 0o600) })
}

func TestRealToolsExportNamesAFileItCannotRead(t *testing.T) {
	cases := map[string]struct {
		files  []string
		locked string
	}{
		"between others": {[]string{"n1.txt", "n2.txt", "n3.txt"}, "n2.txt"},
		"last":           {[]string{"n1.txt", "n2.txt"}, "n2.txt"},
		"alone":          {[]string{"n1.txt"}, "n1.txt"},
		"copied in":      {[]string{"src/a.go"}, "src/a.go"},
		"a .gitignore":   {[]string{"src/.gitignore"}, "src/.gitignore"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			h := realToolsHarness(t)
			for _, f := range c.files {
				h.write(h.sandbox, f, "changed\n")
			}
			lock000(t, h.sandbox, c.locked)
			_, _, err := h.export(ExportOptions{})
			require.ErrorContains(t, err, strconv.Quote(c.locked))
			require.ErrorContains(t, err, "cannot read")
			require.NotContains(t, err.Error(), "kept changing")
			require.NoError(t, os.Chmod(filepath.Join(h.sandbox, c.locked), 0o644))
			require.Contains(t, h.patch(ExportOptions{}), "b/"+c.locked, "following the advice works")
		})
	}
}

func TestRealToolsExportSkipsAnUnreadableFileGitIgnores(t *testing.T) {
	h := realToolsHarness(t)
	h.write(h.sandbox, ".gitignore", "*.key\n")
	h.write(h.sandbox, "x.key", "k\n")
	lock000(t, h.sandbox, "x.key")
	require.NotContains(t, h.patch(ExportOptions{}), "x.key")
}

func TestRealToolsExportReadsAgainWhenAFileMoves(t *testing.T) {
	moves := map[string]func(*testing.T, *exportHarness){
		"vanished": func(t *testing.T, h *exportHarness) {},
		"now a folder": func(t *testing.T, h *exportHarness) {
			require.NoError(t, os.Mkdir(filepath.Join(h.sandbox, "moving"), 0o755))
		},
		"now a pipe": func(t *testing.T, h *exportHarness) {
			require.NoError(t, syscall.Mkfifo(filepath.Join(h.sandbox, "moving"), 0o644))
		},
	}
	for name, move := range moves {
		t.Run(name, func(t *testing.T) {
			h := realToolsHarness(t)
			h.write(h.sandbox, "moving", "m\n")
			h.write(h.sandbox, "steady", "s\n")
			moved := false
			h.beforeRead = func(script string, _ int) {
				if script == pullScript && !moved {
					moved = true
					require.NoError(t, os.Remove(filepath.Join(h.sandbox, "moving")))
					move(t, h)
				}
			}
			patch := h.patch(ExportOptions{})
			require.True(t, moved)
			require.Contains(t, patch, "b/steady")
			require.NotContains(t, patch, "b/moving")
		})
	}
}

func TestRealToolsExportNamesTheFileThatKeepsMoving(t *testing.T) {
	h := realToolsHarness(t)
	p := filepath.Join(h.sandbox, "moving")
	h.beforeRead = func(script string, _ int) {
		if script == pullScript {
			require.NoError(t, os.Remove(p))
		} else {
			require.NoError(t, os.WriteFile(p, []byte("m\n"), 0o644))
		}
	}
	_, _, err := h.export(ExportOptions{})
	require.ErrorContains(t, err, "kept changing")
	require.ErrorContains(t, err, `"moving"`)
}

func TestRealToolsExportCarriesOddFiles(t *testing.T) {
	h := realToolsHarness(t)
	names := []string{strings.Repeat("n", 200), strings.Repeat("d23456789/", 25) + "leaf", "-x", "--help", "*", "sp ", "nl\nx", `back\slash`, "'q\"", "c\x01d"}
	for _, n := range names {
		h.write(h.sandbox, n, "odd\n")
	}
	h.write(h.sandbox, "hard1", "h\n")
	require.NoError(t, os.Link(filepath.Join(h.sandbox, "hard1"), filepath.Join(h.sandbox, "hard2")))
	require.NoError(t, os.Symlink(strings.Repeat("t", 300), filepath.Join(h.sandbox, "far")))
	require.NoError(t, os.Remove(filepath.Join(h.sandbox, "src/b.go")))
	_, stderr, err := h.export(ExportOptions{Apply: true})
	require.NoError(t, err, stderr)
	require.Equal(t, treeOf(t, h.sandbox, false), treeOf(t, h.host, false))
}
