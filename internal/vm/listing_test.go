package vm

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func listing(records ...string) *bytes.Reader {
	var b bytes.Buffer
	for _, r := range records {
		b.WriteString(r)
		b.WriteByte(0)
	}
	return bytes.NewReader(b.Bytes())
}

func TestParseListingReadsFindRecords(t *testing.T) {
	nfd := "cafe\u0301.txt"
	entries, err := parseListing(listing(
		"l 777 11 1797983186.0657495030 1797983186.0657495030 abs-link",
		"f 644 2 1797983130.0000000000 1797983185.5897493630 a file with spaces",
		"d 755 4096 1797983186.0708095880 1797983186.0708095880 sub",
		"f 755 10 1797983186.0640298360 1797983186.0652108780 sub/exec.sh",
		"f 644 4 1797983186.07 1797983186.07 "+nfd,
		"f 644 3 1797983186.0721111720 1797983186.0721111720 new\nline.txt",
		"g 0 0 0 0 .git",
		"g 0 0 0 0 vendor/x/.git",
		"end 0",
	), maxListEntries)
	require.NoError(t, err)
	require.Len(t, entries, 7, "the top .git is dropped, a nested one is kept")

	require.Equal(t, listEntry{kind: 'l', mode: 0o777, size: 11, mtime: fileTime{1797983186, 65749503}, ctime: fileTime{1797983186, 65749503}, name: "abs-link"}, entries[0])
	require.Equal(t, "a file with spaces", entries[1].name)
	require.Equal(t, fileTime{1797983185, 589749363}, entries[1].ctime)
	require.Equal(t, byte('d'), entries[2].kind)
	require.Equal(t, uint32(0o755), entries[3].mode)
	require.Equal(t, nfd, entries[4].name, "names are kept as raw bytes, not normalised")
	require.Equal(t, fileTime{1797983186, 70000000}, entries[4].mtime)
	require.Equal(t, "new\nline.txt", entries[5].name)
	require.Equal(t, listEntry{kind: 'g', name: "vendor/x/.git"}, entries[6])
}

func TestParseListingRefusesAnIncompleteOrFailedList(t *testing.T) {
	ok := "f 644 1 1.0 1.0 a"
	cases := map[string]string{
		"no end marker":            ok + "\x00",
		"find failed":              ok + "\x00end 1\x00",
		"data after the end":       ok + "\x00end 0\x00" + ok + "\x00",
		"last record not ended":    ok + "\x00end 0",
		"empty":                    "",
		"unknown type":             "x 644 1 1.0 1.0 a\x00end 0\x00",
		"two letter type":          "ff 644 1 1.0 1.0 a\x00end 0\x00",
		"too few fields":           "f 644 1 1.0 a\x00end 0\x00",
		"bad mode":                 "f 99 1 1.0 1.0 a\x00end 0\x00",
		"mode with file type bits": "f 100644 1 1.0 1.0 a\x00end 0\x00",
		"negative size":            "f 644 -1 1.0 1.0 a\x00end 0\x00",
		"bad time":                 "f 644 1 x.0 1.0 a\x00end 0\x00",
		"bad nested repo record":   "g 0 0 0 0 vendor/x\x00end 0\x00",
		"bad name":                 "f 644 1 1.0 1.0 a/../b\x00end 0\x00",
		"path over the limit":      "f 644 1 1.0 1.0 " + strings.Repeat("a/", 2100) + "a\x00end 0\x00",
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := parseListing(strings.NewReader(input), maxListEntries)
			require.Error(t, err)
			var le *listingError
			require.True(t, errors.As(err, &le), "a listing problem is a listingError: %v", err)
		})
	}
}

func TestParseListingStopsOverTheEntryLimit(t *testing.T) {
	var records []string
	for i := 0; i < 4; i++ {
		records = append(records, fmt.Sprintf("f 644 1 1.0 1.0 f%d", i))
	}
	records = append(records, "end 0")
	_, err := parseListing(listing(records...), 3)
	require.ErrorContains(t, err, "more than 3 entries")

	entries, err := parseListing(listing(records...), 4)
	require.NoError(t, err)
	require.Len(t, entries, 4)
}

func TestValidateExportName(t *testing.T) {
	good := []string{
		"a", "a/b/c.txt", ".gitignore", ".github/workflows/x.yml", "x.git", "git", ".gitx",
		"a b", "new\nline", "cafe\u0301", strings.Repeat("a", maxPartBytes),
	}
	for _, name := range good {
		require.NoError(t, validateExportName(name), "%q", name)
	}
	bad := []string{
		"", "/abs", "a//b", "a/./b", "a/../b", "..", "a/", "./a",
		"\xff\xfe", strings.Repeat("a", maxPartBytes+1),
		strings.Repeat("a/", maxPathBytes/2) + "a",
		".git", "a/.git/config", ".GIT/config", "sub/.Git", ".git ", ".git.", ".git. .",
		"git~1", "GIT~1/x", ".g\u200cit", ".git\ufeff", ".git::$INDEX_ALLOCATION",
	}
	for _, name := range bad {
		require.Error(t, validateExportName(name), "%q", name)
	}
}

func TestParseFindTime(t *testing.T) {
	for in, want := range map[string]fileTime{
		"0":                     {},
		"12":                    {sec: 12},
		"12.5":                  {sec: 12, nsec: 500000000},
		"12.0000000010":         {sec: 12, nsec: 1},
		"1797983186.0657495030": {sec: 1797983186, nsec: 65749503},
	} {
		got, err := parseFindTime([]byte(in))
		require.NoError(t, err, in)
		require.Equal(t, want, got, in)
	}
	for _, in := range []string{"", "x", "1.x", "1.-5"} {
		_, err := parseFindTime([]byte(in))
		require.Error(t, err, in)
	}
}
