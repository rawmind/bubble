package vm

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/copyrecord"
)

func TestASavedListingReadsBackTheSame(t *testing.T) {
	entries := []listEntry{
		{kind: 'f', mode: 0o644, size: 12, mtime: fileTime{1700000000, 5}, ctime: fileTime{1700000001, 999999999}, name: "a b\nc"},
		{kind: 'd', mode: 0o755, mtime: fileTime{0, 0}, ctime: fileTime{0, 1}, name: "dir"},
		{kind: 'l', mode: 0o777, size: 3, mtime: fileTime{-1, 500000000}, ctime: fileTime{-2, 250000000}, name: "caf\u00e9"},
		{kind: 'u', mode: 0, size: 1, mtime: fileTime{-3, 0}, ctime: fileTime{7, 100}, name: "locked"},
		{kind: 'g', name: "dir/.git"},
	}
	got, err := decodeListing(encodeListing(entries))
	require.NoError(t, err)
	require.Equal(t, entries, got)
	got, err = decodeListing(encodeListing(nil))
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestACopySavesTheListingOfTheSandbox(t *testing.T) {
	dir := hostRepoForRecordTest(t)
	cfg := config.Config{Name: "vm", SandboxDir: realTestDir(t)}
	require.NoError(t, os.MkdirAll(filepath.Dir(cfg.RunUserIDsCachePath()), 0o755))
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("1000:1000\n"), 0o600))
	recordDir := copyRecordDir(cfg, copyRecordKey(""))
	origCopy, origSave, origShell, origOutput, origJail, origNotices := recordedCopy, saveCopyListing, runShellExec, runShellOutput, runJailCommand, workspaceNoticeWriter
	t.Cleanup(func() {
		recordedCopy, saveCopyListing, runShellExec, runShellOutput, runJailCommand, workspaceNoticeWriter = origCopy, origSave, origShell, origOutput, origJail, origNotices
	})
	recordedCopy, saveCopyListing = defaultRecordedCopy, defaultSaveCopyListing
	var notices bytes.Buffer
	workspaceNoticeWriter = &notices
	runShellExec = func(_ string, args ...string) ([]byte, error) {
		if strings.Contains(strings.Join(args, " "), "jail-check") {
			return []byte("bubble-jail: ok"), nil
		}
		return nil, nil
	}
	runShellOutput = func(string, ...string) ([]byte, []byte, error) { return []byte("/home/lima\n"), nil, nil }
	push := func() ([]string, error) { return nil, nil }
	copyIn := func() error {
		require.NoError(t, recordedCopy(copyrecord.Job{Source: dir, Dir: recordDir, Notices: io.Discard}, push))
		return saveCopyListing(lockFor(cfg), "vm", cfg, "/home/lima/workspace", recordDir)
	}
	saved := func() ([]byte, bool) {
		rec, err := copyrecord.Open(recordDir)
		require.NoError(t, err)
		return rec.SavedListing()
	}

	runJailCommand = func(_ string, _ time.Duration, _ []byte, consume func(io.Reader) error, _ ...string) ([]byte, error) {
		return nil, consume(strings.NewReader("f 644 1 1.5 2.5 a\x00end 0\x00"))
	}
	require.NoError(t, copyIn())
	raw, ok := saved()
	require.True(t, ok)
	entries, err := decodeListing(raw)
	require.NoError(t, err)
	require.Equal(t, []listEntry{{kind: 'f', mode: 0o644, size: 1, mtime: fileTime{1, 500000000}, ctime: fileTime{2, 500000000}, name: "a"}}, entries)
	require.Empty(t, notices.String())

	runJailCommand = func(string, time.Duration, []byte, func(io.Reader) error, ...string) ([]byte, error) {
		return nil, errJailTimeout
	}
	require.NoError(t, copyIn(), "a copy without a listing is still a copy")
	require.Contains(t, notices.String(), "could not save the list of copied files")
	_, ok = saved()
	require.False(t, ok, "the listing of the copy before is not taken for this one")

	runJailCommand = func(string, time.Duration, []byte, func(io.Reader) error, ...string) ([]byte, error) {
		return nil, errJailInterrupted
	}
	require.ErrorIs(t, copyIn(), errJailInterrupted, "Ctrl-C stops bubble instead of starting the session")
}
