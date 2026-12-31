package workspace

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExistingFile(t *testing.T) {
	home := setup(t)
	dir := filepath.Join(home, ".config", "bubble", "workspaces")
	write(t, home, "broken", "nonsense: [\n")
	require.NoError(t, os.Symlink(filepath.Join(dir, "broken.yaml"), filepath.Join(dir, "link.yaml")))
	require.NoError(t, os.Symlink("/nowhere", filepath.Join(dir, "dangling.yaml")))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "folder.yaml"), 0o755))

	for _, name := range []string{"broken", "link"} {
		file, err := ExistingFile(name)
		require.NoError(t, err)
		require.Equal(t, filepath.Join(dir, name+".yaml"), file)
	}
	for name, want := range map[string]string{
		"other": "there is no workspace other", "../broken": "is not allowed",
		"dangling": "is a link to a file that does not exist", "folder": "is not a regular file",
	} {
		_, err := ExistingFile(name)
		require.ErrorContains(t, err, want)
	}
}
