package vm

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	maxListEntries  = 2_000_000
	maxPathBytes    = 4096
	maxPartBytes    = 255
	maxRecordFields = 96
)

const listScript = `find . -mindepth 1 \( -name .git -prune -printf 'g 0 0 0 0 %P\0' \) -o -printf '%y %m %s %T@ %C@ %P\0'; printf 'end %d\0' "$?"`

type fileTime struct {
	sec  int64
	nsec int32
}

type listEntry struct {
	kind  byte
	mode  uint32
	size  int64
	mtime fileTime
	ctime fileTime
	name  string
}

type listingError struct{ msg string }

func (e *listingError) Error() string { return "bubble: error: " + e.msg }

func listingFail(format string, args ...any) error {
	return &listingError{msg: fmt.Sprintf(format, args...)}
}

func listCopy(j jailSpec) ([]listEntry, error) {
	var entries []listEntry
	err := runJail(j, nil, listScript, func(r io.Reader) error {
		var perr error
		entries, perr = parseListing(r, maxListEntries)
		return perr
	})
	if err != nil {
		return nil, err
	}
	return entries, nil
}

func parseListing(r io.Reader, limit int) ([]listEntry, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), maxPathBytes+maxRecordFields+1)
	sc.Split(splitNUL)
	var entries []listEntry
	ended := false
	for sc.Scan() {
		rec := sc.Bytes()
		if ended {
			return nil, listingFail("the sandbox file list has data after its end marker")
		}
		if bytes.HasPrefix(rec, []byte("end ")) {
			if string(rec) != "end 0" {
				return nil, listingFail("listing the sandbox files failed (find ended with %q); a folder the sandbox user cannot read, or a tree changing during the read, causes this", strings.TrimPrefix(string(rec), "end "))
			}
			ended = true
			continue
		}
		e, err := parseListRecord(rec)
		if err != nil {
			return nil, err
		}
		if e.kind == 'g' && e.name == ".git" {
			continue
		}
		if len(entries) >= limit {
			return nil, listingFail("the sandbox copy has more than %d entries; bubble stops instead of exporting part of it", limit)
		}
		entries = append(entries, e)
	}
	if err := sc.Err(); err != nil {
		if err == bufio.ErrTooLong {
			return nil, listingFail("the sandbox file list has a path longer than %d bytes", maxPathBytes)
		}
		return nil, listingFail("reading the sandbox file list failed: %v", err)
	}
	if !ended {
		return nil, listingFail("the sandbox file list was cut off before its end marker")
	}
	return entries, nil
}

func splitNUL(data []byte, atEOF bool) (int, []byte, error) {
	if i := bytes.IndexByte(data, 0); i >= 0 {
		return i + 1, data[:i], nil
	}
	if atEOF && len(data) > 0 {
		return 0, nil, fmt.Errorf("the last record has no NUL terminator")
	}
	return 0, nil, nil
}

func parseListRecord(rec []byte) (listEntry, error) {
	fields := bytes.SplitN(rec, []byte(" "), 6)
	if len(fields) != 6 || len(fields[0]) != 1 {
		return listEntry{}, listingFail("the sandbox file list has a record bubble cannot read: %q", truncateRecord(rec))
	}
	e := listEntry{kind: fields[0][0], name: string(fields[5])}
	if !strings.ContainsRune("fdlpscbg", rune(e.kind)) {
		return listEntry{}, listingFail("the sandbox file list has an unknown file type %q for %q", string(e.kind), e.name)
	}
	mode, err := strconv.ParseUint(string(fields[1]), 8, 32)
	if err != nil || mode > 0o7777 {
		return listEntry{}, listingFail("the sandbox file list has a bad mode for %q", e.name)
	}
	e.mode = uint32(mode)
	if e.size, err = strconv.ParseInt(string(fields[2]), 10, 64); err != nil || e.size < 0 {
		return listEntry{}, listingFail("the sandbox file list has a bad size for %q", e.name)
	}
	if e.mtime, err = parseFindTime(fields[3]); err != nil {
		return listEntry{}, listingFail("the sandbox file list has a bad modification time for %q", e.name)
	}
	if e.ctime, err = parseFindTime(fields[4]); err != nil {
		return listEntry{}, listingFail("the sandbox file list has a bad change time for %q", e.name)
	}
	check := e.name
	if e.kind == 'g' {
		if e.name == ".git" {
			return e, nil
		}
		if !strings.HasSuffix(e.name, "/.git") {
			return listEntry{}, listingFail("the sandbox file list has a bad nested repo record for %q", e.name)
		}
		check = strings.TrimSuffix(e.name, "/.git")
	}
	if err := validateExportName(check); err != nil {
		return listEntry{}, err
	}
	return e, nil
}

func parseFindTime(b []byte) (fileTime, error) {
	s := string(b)
	secPart, frac, _ := strings.Cut(s, ".")
	sec, err := strconv.ParseInt(secPart, 10, 64)
	if err != nil {
		return fileTime{}, err
	}
	if len(frac) > 9 {
		frac = frac[:9]
	}
	frac += strings.Repeat("0", 9-len(frac))
	nsec, err := strconv.ParseInt(frac, 10, 32)
	if err != nil || nsec < 0 {
		return fileTime{}, fmt.Errorf("bad fraction")
	}
	return fileTime{sec: sec, nsec: int32(nsec)}, nil
}

func truncateRecord(rec []byte) string {
	if len(rec) > 80 {
		rec = rec[:80]
	}
	return string(rec)
}

func validateExportName(name string) error {
	switch {
	case name == "":
		return listingFail("the sandbox has a file with an empty name")
	case len(name) > maxPathBytes:
		return listingFail("the sandbox has a path longer than %d bytes: %q", maxPathBytes, truncateRecord([]byte(name)))
	case !utf8.ValidString(name):
		return listingFail("the sandbox has a file name that is not valid UTF-8: %q", name)
	case strings.HasPrefix(name, "/"):
		return listingFail("the sandbox file list has an absolute path: %q", name)
	}
	for _, part := range strings.Split(name, "/") {
		switch {
		case part == "" || part == "." || part == "..":
			return listingFail("the sandbox file list has a path with an empty, . or .. part: %q", name)
		case len(part) > maxPartBytes:
			return listingFail("the sandbox has a file name part longer than %d bytes: %q", maxPartBytes, name)
		case isDotGitLike(part):
			return listingFail("the sandbox has a path that git would treat as a .git folder: %q", name)
		}
	}
	return nil
}

func isDotGitLike(part string) bool {
	s := strings.Map(func(r rune) rune {
		if isHFSIgnorable(r) {
			return -1
		}
		return r
	}, part)
	s = strings.ToLower(s)
	if i := strings.IndexByte(s, ':'); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimRight(s, " .")
	return s == ".git" || s == "git~1"
}

func isHFSIgnorable(r rune) bool {
	switch {
	case r >= 0x200c && r <= 0x200f,
		r >= 0x202a && r <= 0x202e,
		r >= 0x206a && r <= 0x206f,
		r == 0xfeff:
		return true
	}
	return false
}
