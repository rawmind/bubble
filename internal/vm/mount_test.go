package vm

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMountSetAddFile_AppendsEntry(t *testing.T) {
	var ms MountSet

	ms.AddFile("/container/config", "/vm/config", 0o640, "1000:1000", []byte("hello"))

	require.Len(t, ms.Files, 1)
	require.Equal(t, "/container/config", ms.Files[0].ContainerEntry.Path)
	require.Equal(t, 0o640, ms.Files[0].ContainerEntry.Permission)
	require.Equal(t, "1000:1000", ms.Files[0].ContainerEntry.Owner)
	require.Equal(t, "/vm/config", ms.Files[0].VMPath)
	require.Equal(t, []byte("hello"), ms.Files[0].InitContent)
}

func TestMountSetAddDirectory_AppendsEntry(t *testing.T) {
	var ms MountSet

	ms.AddDirectory("/container/data", "/vm/data", 0o755, "1000:1000", true)

	require.Len(t, ms.Directories, 1)
	require.Equal(t, "/container/data", ms.Directories[0].ContainerEntry.Path)
	require.Equal(t, 0o755, ms.Directories[0].ContainerEntry.Permission)
	require.Equal(t, "1000:1000", ms.Directories[0].ContainerEntry.Owner)
	require.True(t, ms.Directories[0].CreateIfMissing)
}

func TestMountFileInit_WritesContentAndPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.txt")
	mf := MountFile{
		ContainerEntry: Entry{
			Path:       path,
			Permission: 0o640,
		},
		InitContent: []byte("content"),
	}

	require.NoError(t, mf.Init())

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, []byte("content"), data)

	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o640), info.Mode().Perm())
}

func TestMountFileInit_ReturnsErrorWhenParentDoesNotExist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "config.txt")
	mf := MountFile{
		ContainerEntry: Entry{
			Path:       path,
			Permission: 0o644,
		},
		InitContent: []byte("content"),
	}

	err := mf.Init()
	require.Error(t, err)
	require.Contains(t, err.Error(), "failed to write file")
	require.Contains(t, err.Error(), path)
}

func TestMountSetToScript_IncludesDirectoriesFilesAndOwners(t *testing.T) {
	var ms MountSet
	ms.AddDirectory("/etc/bubble", "/vm/etc/bubble", 0o755, "1000:1000", true)
	ms.AddFile("/etc/bubble/config", "/vm/etc/bubble/config", 0o600, "1000:1000", []byte("line1\nline2"))

	script := ms.ToScript()

	require.Contains(t, script, "set -e\n")
	require.Contains(t, script, "mkdir -p -m 0755 \"/etc/bubble\"\n")
	require.Contains(t, script, "chown -R 1000:1000 \"/etc/bubble\"\n")
	require.Contains(t, script, "if [ ! -f \"/etc/bubble/config\" ]; then")
	require.Contains(t, script, "printf \"line1\\nline2\" > \"/etc/bubble/config\"")
	require.Contains(t, script, "chmod 0600 \"/etc/bubble/config\"")
	require.Contains(t, script, "chown -R 1000:1000 \"/etc/bubble/config\"\n")
}

func TestMountSetToScript_OmitsChownWhenOwnerEmpty(t *testing.T) {
	var ms MountSet
	ms.AddDirectory("/etc/bubble", "/vm/etc/bubble", 0o755, "", true)
	ms.AddFile("/etc/bubble/config", "/vm/etc/bubble/config", 0o644, "", []byte("x"))

	script := ms.ToScript()

	require.NotContains(t, script, "chown -R")
}

func TestMountSetMerge_AppendsEntriesInOrder(t *testing.T) {
	first := MountSet{}
	first.AddFile("/one", "/vm/one", 0o644, "", []byte("1"))
	first.AddDirectory("/one-dir", "/vm/one-dir", 0o755, "", true)

	second := MountSet{}
	second.AddFile("/two", "/vm/two", 0o644, "", []byte("2"))
	second.AddDirectory("/two-dir", "/vm/two-dir", 0o755, "", true)

	merged := first.Merge(second)

	require.Len(t, merged.Files, 2)
	require.Equal(t, "/one", merged.Files[0].ContainerEntry.Path)
	require.Equal(t, "/two", merged.Files[1].ContainerEntry.Path)

	require.Len(t, merged.Directories, 2)
	require.Equal(t, "/one-dir", merged.Directories[0].ContainerEntry.Path)
	require.Equal(t, "/two-dir", merged.Directories[1].ContainerEntry.Path)
}
