package export

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func lockFolder(t *testing.T, h *exportHarness, name string, mode os.FileMode) {
	t.Helper()
	p := filepath.Join(h.sandbox, name)
	require.NoError(t, os.Chmod(p, mode))
	t.Cleanup(func() { _ = os.Chmod(p, 0o755) })
}

func TestRealToolsExportSkipsALockedFolderThatStaysOutAnyway(t *testing.T) {
	cases := map[string]Options{
		"node_modules/a/locked": {},
		"node_modules":          {},
		"hidden/locked":         {},
		"new":                   {NoUntracked: true},
	}
	for dir, opts := range cases {
		for _, mode := range []os.FileMode{0, 0o400, 0o100} {
			h := realToolsHarness(t)
			h.write(h.host, ".gitignore", "node_modules/\n")
			h.write(h.host, ".bubbleignore", "hidden/\n")
			h.commitAll()
			h.copyIn()
			h.write(h.sandbox, "src/a.go", "package changed\n")
			h.write(h.sandbox, dir+"/x.txt", "x\n")
			lockFolder(t, h, dir, mode)
			patch := h.patch(opts)
			require.Contains(t, patch, "package changed")
			require.NotContains(t, patch, "x.txt")
		}
	}
}

func TestRealToolsExportNamesALockedFolderItNeeds(t *testing.T) {
	for _, mode := range []os.FileMode{0, 0o400, 0o100} {
		h := realToolsHarness(t)
		h.write(h.sandbox, "new/x.txt", "x\n")
		lockFolder(t, h, "new", mode)
		_, _, err := h.export(Options{})
		require.ErrorContains(t, err, `cannot open these folders`)
		require.ErrorContains(t, err, `"new"`)
		lockFolder(t, h, "new", 0o755)
		require.Contains(t, h.patch(Options{}), "b/new/x.txt", "following the advice works")
	}
}

func TestRealToolsALockedFolderNeverLooksDeleted(t *testing.T) {
	for _, opts := range []Options{{}, {NoUntracked: true}, {Apply: true}} {
		h := realToolsHarness(t)
		h.write(h.sandbox, ".gitignore", "src/\n")
		lockFolder(t, h, "src", 0)
		_, _, err := h.export(opts)
		require.ErrorContains(t, err, `"src"`)
		require.FileExists(t, filepath.Join(h.host, "src/a.go"))
	}
}

func TestALockedFolderWithCopiedIgnoredFilesStopsTheExport(t *testing.T) {
	h := hostWithIgnoredSecret(t)
	h.write(h.host, "node_modules/a/x.js", "x\n")
	h.copyIn()
	lockFolder(t, h, "node_modules/a", 0)
	_, _, err := h.export(Options{})
	require.ErrorContains(t, err, `"node_modules/a"`)
}

func TestAFileReplacedByALockedFolderStopsTheExport(t *testing.T) {
	h := basicHarness(t)
	require.NoError(t, os.Remove(filepath.Join(h.sandbox, "src/a.go")))
	require.NoError(t, os.Mkdir(filepath.Join(h.sandbox, "src/a.go"), 0o755))
	lockFolder(t, h, "src/a.go", 0)
	_, _, err := h.export(Options{})
	require.ErrorContains(t, err, `cannot open these folders`)
}
