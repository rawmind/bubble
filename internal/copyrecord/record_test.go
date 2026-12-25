package copyrecord

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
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

func requireDamaged(t *testing.T, err error) {
	t.Helper()
	require.ErrorContains(t, err, "is damaged")
	require.ErrorContains(t, err, "Do not run `bubble reset`")
	require.NotErrorIs(t, err, ErrNoRecord, "no record would send the user to `bubble reset`, which discards the sandbox's work")
}

func TestOpenSaysARecordWhoseStoreLacksItsTreeIsDamaged(t *testing.T) {
	h, rec := copiedRecord(t)
	object := filepath.Join(h.dir("main"), copyRecordStoreDir, "objects", rec.Tree[:2], rec.Tree[2:])
	require.NoError(t, os.Chmod(object, 0o600))
	require.NoError(t, os.WriteFile(object, []byte("garbage"), 0o600))
	_, err := Open(h.dir("main"))
	requireDamaged(t, err)

	require.NoError(t, os.Remove(object))
	_, err = Open(h.dir("main"))
	requireDamaged(t, err)

	require.NoError(t, os.RemoveAll(filepath.Join(h.dir("main"), copyRecordStoreDir, "objects")))
	_, err = Open(h.dir("main"))
	requireDamaged(t, err)
}

func TestOpenSaysARecordThatIsNotJSONIsDamaged(t *testing.T) {
	h, _ := copiedRecord(t)
	p := filepath.Join(h.dir("main"), copyRecordFile)
	for _, content := range []string{"", `{"version": 3, "tree": "4b82`} {
		require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
		_, err := Open(h.dir("main"))
		requireDamaged(t, err)
	}
}

func TestOpenSaysARecordWithoutItsFolderListIsDamaged(t *testing.T) {
	h, _ := copiedRecord(t)
	require.NoError(t, os.Remove(filepath.Join(h.dir("main"), dirsFile)))
	_, err := Open(h.dir("main"))
	requireDamaged(t, err)
}

func openWithVersion(t *testing.T, version string) error {
	t.Helper()
	h, _ := copiedRecord(t)
	p := filepath.Join(h.dir("main"), copyRecordFile)
	data, err := os.ReadFile(p)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(p, bytes.Replace(data, []byte(`"version": 3`), []byte(`"version": `+version), 1), 0o600))
	_, err = Open(h.dir("main"))
	return err
}

func TestOpenTreatsAnOlderVersionAsNoRecord(t *testing.T) {
	require.ErrorIs(t, openWithVersion(t, "1"), ErrNoRecord)
	require.ErrorIs(t, openWithVersion(t, "2"), ErrNoRecord)
}

func TestOpenSaysANewerBubbleWroteARecordOfAHigherVersion(t *testing.T) {
	err := openWithVersion(t, "4")
	require.ErrorContains(t, err, "written by a newer bubble")
	require.NotErrorIs(t, err, ErrNoRecord)
}

func TestTheWorkspaceFindsTheStoreUnderAnyFolderName(t *testing.T) {
	const key = `a:b "c" \d`
	dir := newHostRepo(t)
	writeTestFile(t, dir, "a.txt", "a\n", 0o644)
	h := newRecordHarness(t, dir)
	require.NoError(t, h.copy(key))
	elsewhere := t.TempDir()
	t.Setenv("TMPDIR", filepath.Join(elsewhere, "missing"))
	rec, err := Open(h.dir(key))
	require.NoError(t, err, "checking the record needs no temp folder")
	ws, err := rec.Workspace()
	require.NoError(t, err)
	defer ws.Close()
	_, err = ws.Git(nil, "cat-file", "-e", rec.Tree)
	require.NoError(t, err)
	cmd := ws.Command(context.Background(), "index", "cat-file", "-e", rec.Tree)
	cmd.Dir = elsewhere
	require.NoError(t, cmd.Run(), "the store is found from a folder the caller chose")
}

func keptTree(t *testing.T, rec *Record, content string) string {
	t.Helper()
	ws, err := rec.Workspace()
	require.NoError(t, err)
	defer ws.Close()
	blob, err := ws.Git(strings.NewReader(content), "hash-object", "-w", "--stdin")
	require.NoError(t, err)
	tree, err := ws.Git(strings.NewReader("100644 blob "+strings.TrimSpace(string(blob))+"\tnew.txt\n"), "mktree")
	require.NoError(t, err)
	require.NoError(t, ws.Keep())
	return strings.TrimSpace(string(tree))
}

func TestAdvanceRefusesATreeTheStoreLacksAndChangesNothing(t *testing.T) {
	_, rec := copiedRecord(t)
	before, err := os.ReadFile(filepath.Join(rec.Dir, copyRecordFile))
	require.NoError(t, err)
	require.NoError(t, rec.SaveListing([]byte("end 0\x00")))
	require.NoError(t, rec.SavePendingListing(strings.Repeat("1", 40), []byte("end 0\x00")))

	require.ErrorContains(t, rec.Advance(strings.Repeat("1", 40)), "does not hold the tree")
	require.ErrorContains(t, rec.Advance(emptyTreeSHA256), "internal error", "a sha256 id does not fit a sha1 record")

	after, err := os.ReadFile(filepath.Join(rec.Dir, copyRecordFile))
	require.NoError(t, err)
	require.Equal(t, string(before), string(after))
	_, ok := rec.SavedListing()
	require.True(t, ok, "the listing of the tree the record still names is kept")
	require.FileExists(t, filepath.Join(rec.Dir, pendingListingFile))
}

func TestAnAdvanceCutShortAfterTheRecordMovedIsFinishedByRunningItAgain(t *testing.T) {
	_, rec := copiedRecord(t)
	t1 := keptTree(t, rec, "new\n")
	require.NoError(t, rec.SaveListing([]byte("old\x00")))
	require.NoError(t, rec.SavePendingListing(t1, []byte("new\x00")))
	p := filepath.Join(rec.Dir, copyRecordFile)
	data, err := os.ReadFile(p)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(p, bytes.Replace(data, []byte(rec.Tree), []byte(t1), 1), 0o600))

	cut, err := Open(rec.Dir)
	require.NoError(t, err)
	require.Equal(t, t1, cut.Tree)
	_, ok := cut.SavedListing()
	require.False(t, ok, "the listing of the tree before is not taken for the new tree")

	require.NoError(t, cut.Advance(t1))
	got, ok := cut.SavedListing()
	require.True(t, ok)
	require.Equal(t, "new\x00", string(got))
}

func TestWritingTheMarkerSyncsItsFolder(t *testing.T) {
	_, rec := copiedRecord(t)
	failing := errors.New("sync failed")
	syncFile = func(*os.File) error { return failing }
	t.Cleanup(func() { syncFile = (*os.File).Sync })
	require.ErrorIs(t, rec.WriteMarker(rec.Tree, "/out/changes.patch"), failing, "a marker that may not outlive a power loss is not reported as written")
}

func TestKeepTakesPacksAndCanRunAgain(t *testing.T) {
	_, rec := copiedRecord(t)
	ws, err := rec.Workspace()
	require.NoError(t, err)
	defer ws.Close()
	var ids []string
	for _, content := range []string{"one", "two"} {
		_, err = ws.Git(strings.NewReader("blob\ndata 3\n"+content+"\n"), "-c", "fastimport.unpackLimit=0", "fast-import", "--quiet")
		require.NoError(t, err)
		require.NoError(t, ws.Keep())
		id, err := ws.Git(strings.NewReader(content), "hash-object", "--stdin")
		require.NoError(t, err)
		ids = append(ids, strings.TrimSpace(string(id)))
	}
	packs, err := filepath.Glob(filepath.Join(rec.Dir, copyRecordStoreDir, "objects", "pack", "*.pack"))
	require.NoError(t, err)
	require.Len(t, packs, 2)
	other, err := rec.Workspace()
	require.NoError(t, err)
	defer other.Close()
	for _, id := range ids {
		_, err = other.Git(nil, "cat-file", "-e", id)
		require.NoError(t, err)
	}
}

func TestKeepStreamsALargeObjectFile(t *testing.T) {
	_, rec := copiedRecord(t)
	ws, err := rec.Workspace()
	require.NoError(t, err)
	defer ws.Close()
	data := bytes.Repeat([]byte("bubble\n"), 4<<20)
	require.NoError(t, os.MkdirAll(ws.Path("objects/pack"), 0o700))
	require.NoError(t, os.WriteFile(ws.Path("objects/pack/big"), data, 0o644))

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	require.NoError(t, ws.Keep())
	runtime.ReadMemStats(&after)
	require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(len(data)/4), "the file is not held in memory")

	kept := filepath.Join(rec.Dir, copyRecordStoreDir, "objects", "pack", "big")
	info, err := os.Stat(kept)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	got, err := os.ReadFile(kept)
	require.NoError(t, err)
	require.True(t, bytes.Equal(data, got))
}

func TestHostIgnoredNamesTakesNamesThatStartWithAColon(t *testing.T) {
	dir := newHostRepo(t)
	writeTestFile(t, dir, ".gitignore", ":*\n*.log\n", 0o644)
	got, err := HostIgnoredNames(dir, []string{":!x", ":(top)a.txt", "a.log", "a.txt", "sub/:y"})
	require.NoError(t, err, "a name git would read as pathspec magic does not fail the others")
	require.Equal(t, map[string]struct{}{":!x": {}, ":(top)a.txt": {}, "a.log": {}, "sub/:y": {}}, got)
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
