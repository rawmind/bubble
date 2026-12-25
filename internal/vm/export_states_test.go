package vm

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExportSweepsWhatAKilledExportLeft(t *testing.T) {
	h := basicHarness(t)
	dir := copyRecordDir(h.cfg, "main")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "export-killed", "objects"), 0o700))
	_, _, err := h.export(ExportOptions{})
	require.NoError(t, err)
	left, err := filepath.Glob(filepath.Join(dir, "export-*"))
	require.NoError(t, err)
	require.Empty(t, left)
}

func TestSymlinksCountAgainstTheExportLimitAndTheNoteIsShort(t *testing.T) {
	h := basicHarness(t)
	for i := range 50 {
		require.NoError(t, os.Symlink(strings.Repeat("t", 200), filepath.Join(h.sandbox, fmt.Sprintf("l%02d", i))))
	}
	_, stderr, err := h.export(ExportOptions{})
	require.NoError(t, err)
	require.Contains(t, stderr, "and 30 more")
	require.NotContains(t, stderr, `"l49"`)

	orig := maxPullTotalBytes
	t.Cleanup(func() { maxPullTotalBytes = orig })
	maxPullTotalBytes = 1000
	_, _, err = h.export(ExportOptions{})
	require.ErrorContains(t, err, "add up to more than")
}
