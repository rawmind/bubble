package copyrecord

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func copiedRecord(t *testing.T) (*recordHarness, *Record) {
	t.Helper()
	dir := newHostRepo(t)
	writeTestFile(t, dir, "src/a.go", "package a\n", 0o644)
	writeTestFile(t, dir, "secret/.env", "KEY=1\n", 0o600)
	writeTestFile(t, dir, ".bubbleignore", "secret/\n", 0o644)
	h := newRecordHarness(t, dir)
	require.NoError(t, h.copy("main"))
	rec, err := Open(h.dir("main"))
	require.NoError(t, err)
	return h, rec
}

func TestOpenReadsTheRecordAndItsCopiedFolders(t *testing.T) {
	h, rec := copiedRecord(t)
	require.Equal(t, h.meta("main").Tree, rec.Tree)
	require.Equal(t, []string{"secret/"}, rec.BubbleIgnore)
	require.Contains(t, rec.Dirs, "src", "folders the copy took are listed")
	require.NotContains(t, rec.Dirs, "secret", "a folder .bubbleignore kept out is not a copied folder")
	require.Equal(t, emptyTreeSHA1, rec.EmptyTree())
}

func TestOpenWithoutARecordSaysSo(t *testing.T) {
	_, err := Open(t.TempDir())
	require.ErrorIs(t, err, ErrNoRecord)
}

func TestOpenTreatsARecordWhoseTreeIsMissingAsNoRecord(t *testing.T) {
	h, _ := copiedRecord(t)
	require.NoError(t, os.RemoveAll(filepath.Join(h.dir("main"), copyRecordStoreDir, "objects")))
	require.NoError(t, os.MkdirAll(filepath.Join(h.dir("main"), copyRecordStoreDir, "objects"), 0o700))
	_, err := Open(h.dir("main"))
	require.ErrorIs(t, err, ErrNoRecord, "a record that names a tree the store lacks (power loss) is no record")
}

func TestOpenAcceptsAVersion2RecordWithoutCopiedFolders(t *testing.T) {
	h, _ := copiedRecord(t)
	p := filepath.Join(h.dir("main"), copyRecordFile)
	data, err := os.ReadFile(p)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(p, bytes.Replace(data, []byte(`"version": 3`), []byte(`"version": 2`), 1), 0o600))
	require.NoError(t, os.Remove(filepath.Join(h.dir("main"), dirsFile)))
	rec, err := Open(h.dir("main"))
	require.NoError(t, err)
	require.Nil(t, rec.Dirs, "a record from 0.3.x has no folder list; export falls back to the snapshot's folders")
}

func TestOpenRefusesAnUnknownVersion(t *testing.T) {
	h, _ := copiedRecord(t)
	p := filepath.Join(h.dir("main"), copyRecordFile)
	data, err := os.ReadFile(p)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(p, bytes.Replace(data, []byte(`"version": 3`), []byte(`"version": 1`), 1), 0o600))
	_, err = Open(h.dir("main"))
	require.ErrorIs(t, err, ErrNoRecord)
}

func TestTheSavedListingBelongsToOneCopy(t *testing.T) {
	h, rec := copiedRecord(t)
	require.NoError(t, rec.SaveListing([]byte("f 644 1 1.0 1.0 a\x00end 0\x00")))
	got, ok := rec.SavedListing()
	require.True(t, ok)
	require.Equal(t, "f 644 1 1.0 1.0 a\x00end 0\x00", string(got))

	other := *rec
	other.Tree = strings.Repeat("1", 40)
	_, ok = other.SavedListing()
	require.False(t, ok, "a listing saved for another tree is not used")

	require.NoError(t, h.copy("main"))
	again, err := Open(h.dir("main"))
	require.NoError(t, err)
	_, ok = again.SavedListing()
	require.False(t, ok, "a copy-in drops the listing of the copy before it")
}

func TestTheMarkerRoundTripsAndRefusesDamage(t *testing.T) {
	_, rec := copiedRecord(t)
	m, err := rec.ReadMarker()
	require.NoError(t, err)
	require.Nil(t, m)
	require.NoError(t, rec.WriteMarker(rec.Tree, "/out/changes.patch"))
	m, err = rec.ReadMarker()
	require.NoError(t, err)
	require.Equal(t, &Marker{Tree: rec.Tree, Patch: "/out/changes.patch"}, m)
	require.Error(t, rec.WriteMarker(rec.Tree, "/out/a\nb"), "a path with a newline cannot be recorded on one line")
	require.NoError(t, os.WriteFile(filepath.Join(rec.Dir, markerFile), []byte("garbage\n"), 0o600))
	_, err = rec.ReadMarker()
	require.ErrorContains(t, err, "damaged")
	require.NoError(t, rec.RemoveMarker())
	require.NoError(t, rec.RemoveMarker(), "removing a missing marker is fine")
}

func TestACopyInDropsTheMarkerAndSaysWhereThePatchIs(t *testing.T) {
	h, rec := copiedRecord(t)
	require.NoError(t, rec.WriteMarker(rec.Tree, "/out/changes.patch"))
	h.notices.Reset()
	require.NoError(t, h.copy("main"))
	require.NoFileExists(t, filepath.Join(rec.Dir, markerFile))
	require.Contains(t, h.notices.String(), "/out/changes.patch")
}

func TestAdvanceMovesTheTreeAndTakesThePendingListing(t *testing.T) {
	_, rec := copiedRecord(t)
	ws, err := rec.Workspace()
	require.NoError(t, err)
	defer ws.Close()
	blob, err := ws.Git(strings.NewReader("new\n"), "hash-object", "-w", "--stdin")
	require.NoError(t, err)
	_, err = ws.Git(nil, "read-tree", rec.Tree)
	require.NoError(t, err)
	_, err = ws.Git(strings.NewReader("100644 "+strings.TrimSpace(string(blob))+"\tnew.txt\x00"), "update-index", "-z", "--index-info")
	require.NoError(t, err)
	out, err := ws.Git(nil, "write-tree")
	require.NoError(t, err)
	t1 := strings.TrimSpace(string(out))

	other, err := rec.Workspace()
	require.NoError(t, err)
	_, err = other.Git(nil, "cat-file", "-e", t1)
	other.Close()
	require.Error(t, err, "objects of an export stay out of the store until it is kept")

	require.NoError(t, ws.Keep())
	require.NoError(t, rec.SavePendingListing(t1, []byte("end 0\x00")))
	require.NoError(t, rec.Advance(t1))
	again, err := Open(rec.Dir)
	require.NoError(t, err)
	require.Equal(t, t1, again.Tree)
	got, ok := again.SavedListing()
	require.True(t, ok, "the listing saved for the new tree becomes the hint")
	require.Equal(t, "end 0\x00", string(got))
	require.Equal(t, []string{"secret/"}, again.BubbleIgnore, "moving the record keeps the copy's rules")
}

func TestAdvanceWithoutAPendingListingDropsTheOldOne(t *testing.T) {
	_, rec := copiedRecord(t)
	require.NoError(t, rec.SaveListing([]byte("end 0\x00")))
	require.NoError(t, rec.Advance(rec.Tree))
	_, err := os.Lstat(filepath.Join(rec.Dir, listingFile))
	require.True(t, errors.Is(err, os.ErrNotExist))
	require.Error(t, rec.Advance("nope"))
}

func TestTheWorkspaceGitReadsNoUserOrRepoConfig(t *testing.T) {
	_, rec := copiedRecord(t)
	home := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[core]\n\tattributesFile = /etc/passwd\n[diff]\n\texternal = /bin/false\n"), 0o644))
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))
	t.Setenv("GIT_DIR", "/nonexistent")
	ws, err := rec.Workspace()
	require.NoError(t, err)
	defer ws.Close()
	out, err := ws.Git(nil, "config", "--list", "--show-origin")
	require.NoError(t, err)
	require.NotContains(t, string(out), "external", "no user config reaches the store's git")
	require.Contains(t, string(out), "attr.tree="+rec.EmptyTree())
	require.Contains(t, string(out), "core.hookspath=/dev/null")
}

func TestTheRecordKeepsGitignoreFilesAboveTheProjectFolder(t *testing.T) {
	top := newHostRepo(t)
	writeTestFile(t, top, ".gitignore", "*.log\n", 0o644)
	writeTestFile(t, top, "apps/.gitignore", "scratch/\n", 0o644)
	require.NoError(t, os.Symlink("../.gitignore", filepath.Join(top, "apps", "web-link")))
	proj := filepath.Join(top, "apps", "web", " proj ")
	writeTestFile(t, proj, "src/a.go", "package a\n", 0o644)
	writeTestFile(t, proj, ".gitignore", "local\n", 0o644)
	h := newRecordHarness(t, proj)
	require.NoError(t, h.copy("main"))
	rec, err := Open(h.dir("main"))
	require.NoError(t, err)
	require.Equal(t, "apps/web/ proj ", rec.Prefix)
	require.Equal(t, map[string][]byte{"": []byte("*.log\n"), "apps": []byte("scratch/\n")}, rec.Above,
		"only files above the project are kept; the project's own .gitignore is in the snapshot")

	require.NoError(t, rec.Advance(rec.Tree))
	again, err := Open(h.dir("main"))
	require.NoError(t, err)
	require.Equal(t, rec.Above, again.Above, "moving the record forward keeps them")
	require.Equal(t, rec.Prefix, again.Prefix)

	_, whole := copiedRecord(t)
	require.Empty(t, whole.Prefix)
	require.Empty(t, whole.Above)
}
