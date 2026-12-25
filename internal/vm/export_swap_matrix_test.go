package vm

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

type pathKind struct {
	name string
	make func(t *testing.T, root string)
}

func putAll(t *testing.T, root string, files map[string]string, dirs ...string) {
	t.Helper()
	for name, content := range files {
		writeRecordTestFile(t, root, name, content)
	}
	for _, d := range dirs {
		require.NoError(t, os.MkdirAll(filepath.Join(root, d), 0o755))
	}
}

var pathKinds = []pathKind{
	{"absent", func(*testing.T, string) {}},
	{"file", func(t *testing.T, root string) { putAll(t, root, map[string]string{"p": "file\n"}) }},
	{"link to a folder", func(t *testing.T, root string) {
		require.NoError(t, os.Symlink("real", filepath.Join(root, "p")))
	}},
	{"link to a file", func(t *testing.T, root string) {
		require.NoError(t, os.Symlink("other.txt", filepath.Join(root, "p")))
	}},
	{"folder", func(t *testing.T, root string) {
		putAll(t, root, map[string]string{"p/a.txt": "p\n", "p/sub/b.txt": "b\n"})
	}},
	{"folder with an empty subfolder", func(t *testing.T, root string) {
		putAll(t, root, map[string]string{"p/a.txt": "p\n"}, "p/empty")
	}},
	{"folder of empty subfolders", func(t *testing.T, root string) { putAll(t, root, nil, "p/empty") }},
	{"empty folder", func(t *testing.T, root string) { putAll(t, root, nil, "p") }},
}

func treeOf(t *testing.T, root string, withDirs bool) map[string]string {
	t.Helper()
	tree := map[string]string{}
	require.NoError(t, filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == root {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		switch {
		case rel == ".git":
			return filepath.SkipDir
		case d.IsDir():
			if withDirs {
				tree[rel] = "folder"
			}
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			tree[rel] = "link " + target
			return err
		default:
			data, err := os.ReadFile(p)
			tree[rel] = "file " + string(data)
			return err
		}
		return nil
	}))
	return tree
}

func swapHarness(t *testing.T, onHost, inSandbox pathKind) *exportHarness {
	t.Helper()
	h := newExportHarness(t)
	putAll(t, h.host, map[string]string{"other.txt": "other\n", "real/a.txt": "real\n"})
	onHost.make(t, h.host)
	h.commitAll()
	h.copyIn()
	require.NoError(t, os.RemoveAll(filepath.Join(h.sandbox, "p")))
	inSandbox.make(t, h.sandbox)
	h.write(h.sandbox, "other.txt", "edited\n")
	return h
}

func isDir(t *testing.T, path string) bool {
	t.Helper()
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}

func TestApplyLandsEverySwapOfWhatStandsAtAPath(t *testing.T) {
	for _, from := range pathKinds {
		for _, to := range pathKinds {
			t.Run(from.name+" becomes "+to.name, func(t *testing.T) {
				h := swapHarness(t, from, to)
				before := treeOf(t, h.host, true)
				_, stderr, err := h.export(ExportOptions{Apply: true})
				_, lerr := os.Lstat(filepath.Join(h.sandbox, "p"))
				needsEmptyFolderGone := isDir(t, filepath.Join(h.host, "p/empty")) && lerr == nil && !isDir(t, filepath.Join(h.sandbox, "p"))
				if needsEmptyFolderGone {
					require.ErrorContains(t, err, `"p/empty"`)
					require.ErrorContains(t, err, "Nothing was written")
					require.NotContains(t, err.Error(), "reset", "an empty folder is no reason to discard the sandbox")
					require.Equal(t, before, treeOf(t, h.host, true))
					require.NoError(t, os.Remove(filepath.Join(h.host, "p/empty")))
					_, stderr, err = h.export(ExportOptions{Apply: true})
				}
				require.NoError(t, err, stderr)
				require.Equal(t, treeOf(t, h.sandbox, false), treeOf(t, h.host, false))
				info, _, err := h.export(ExportOptions{Apply: true})
				require.NoError(t, err, "nothing is left pending")
				require.Contains(t, info, "no changes found")
			})
		}
	}
}

func TestApplyNeverStopsHalfwayWhenTheHostDrifted(t *testing.T) {
	folderDrifts := map[string]func(*testing.T, *exportHarness){
		"an untracked file": func(t *testing.T, h *exportHarness) { h.write(h.host, "p/mine.txt", "mine\n") },
		"an empty folder":   func(t *testing.T, h *exportHarness) { putAll(t, h.host, nil, "p/mine") },
		"a symlink": func(t *testing.T, h *exportHarness) {
			require.NoError(t, os.Symlink("../other.txt", filepath.Join(h.host, "p/mine")))
		},
	}
	fileDrift := map[string]func(*testing.T, *exportHarness){
		"a file": func(t *testing.T, h *exportHarness) { h.write(h.host, "p", "mine\n") },
	}
	for _, from := range pathKinds {
		drifts := map[string]map[string]func(*testing.T, *exportHarness){
			"folder": folderDrifts, "empty folder": folderDrifts, "absent": fileDrift,
		}[from.name]
		for drift, apply := range drifts {
			for _, to := range pathKinds {
				t.Run(from.name+" with "+drift+" becomes "+to.name, func(t *testing.T) {
					h := swapHarness(t, from, to)
					apply(t, h)
					before := treeOf(t, h.host, true)
					_, _, err := h.export(ExportOptions{Apply: true})
					after := treeOf(t, h.host, true)
					if err != nil {
						require.NotContains(t, err.Error(), "part way")
						require.Equal(t, before, after, "a refusal changes nothing on the host")
						return
					}
					for name, want := range treeOf(t, h.sandbox, false) {
						require.Equal(t, want, after[name], name)
					}
					for _, name := range []string{"p", "p/mine", "p/mine.txt"} {
						if want, ok := before[name]; ok && from.name+name != "folderp" && from.name+name != "empty folderp" {
							require.Equal(t, want, after[name], "what the user made on the host stays")
						}
					}
				})
			}
		}
	}
}
