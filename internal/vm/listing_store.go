package vm

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"

	"bubble/internal/config"
	"bubble/internal/copyrecord"
	"bubble/internal/readout"
)

func formatFindTime(t fileTime) string {
	if t.sec < 0 && t.nsec > 0 {
		return fmt.Sprintf("-%d.%09d", -(t.sec + 1), 1_000_000_000-int64(t.nsec))
	}
	return fmt.Sprintf("%d.%09d", t.sec, t.nsec)
}

func encodeListing(entries []listEntry) []byte {
	var b bytes.Buffer
	for _, e := range entries {
		fmt.Fprintf(&b, "%c %o %d %s %s %s\x00", e.kind, e.mode, e.size, formatFindTime(e.mtime), formatFindTime(e.ctime), e.name)
	}
	b.WriteString("end 0\x00")
	return b.Bytes()
}

func decodeListing(data []byte) ([]listEntry, error) {
	return parseListing(bytes.NewReader(data), maxListEntries, maxListNameBytes)
}

var saveCopyListing = func(lock workspaceLock, vmName string, cfg config.Config, dest, recordDir string) error {
	err := listIntoRecord(lock, vmName, cfg, dest, recordDir)
	if errors.Is(err, errJailInterrupted) {
		return err
	}
	if err != nil {
		warnNoListing(err)
	}
	return nil
}

func listIntoRecord(lock workspaceLock, vmName string, cfg config.Config, dest, recordDir string) error {
	rec, err := copyrecord.Open(recordDir)
	if errors.Is(err, copyrecord.ErrNoRecord) {
		slog.Debug("no copy record to save a listing into", "dir", recordDir)
		return nil
	}
	if err != nil {
		return err
	}
	j, err := newJailSpec(vmName, cfg, dest)
	if err != nil {
		return err
	}
	entries, err := listCopy(lock, j)
	if err != nil {
		return err
	}
	return rec.SaveListing(encodeListing(entries))
}

func warnNoListing(err error) {
	fmt.Fprintf(workspaceNoticeWriter, "bubble: warning: could not save the list of copied files (%s); each export will read every copied file from the sandbox, which is slower\n", readout.Inline(err.Error()))
}
