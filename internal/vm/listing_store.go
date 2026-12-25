package vm

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"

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

func listIntoRecord(recordDir string, read sandboxReader) error {
	rec, err := copyrecord.Open(recordDir)
	if errors.Is(err, copyrecord.ErrNoRecord) {
		slog.Debug("no copy record to save a listing into", "dir", recordDir)
		return nil
	}
	if err != nil {
		return err
	}
	entries, err := listCopy(read)
	if err != nil {
		return err
	}
	return rec.SaveListing(encodeListing(entries))
}

func warnNoListing(w io.Writer, err error) {
	fmt.Fprintf(w, "bubble: warning: could not save the list of copied files (%s); each export will read every copied file from the sandbox, which is slower\n", readout.Inline(err.Error()))
}
