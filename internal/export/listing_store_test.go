package export

import (
	"testing"

	"github.com/stretchr/testify/require"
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
