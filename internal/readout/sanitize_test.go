package readout

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// The rules asserted here moved out of internal/cli/status.go so internal/vm
// could reuse them (D-C). internal/cli keeps its own tests, which drive the
// real commands; these give the moved rules an owner in their new home.
func TestSanitizers(t *testing.T) {
	cases := []struct {
		name string
		got  string
		want string
	}{
		{"inline flattens tab and newline", Inline("a\tb\nc"), "a b c"},
		{"inline drops carriage return via Console", Inline("x\ry"), "xy"},
		{"inline strips an ANSI SGR sequence", Inline("clau\x1b[31mde-code"), "claude-code"},
		{"field keeps tab and newline", Field("a\tb\nc"), "a\tb\nc"},
		{"field strips an ANSI SGR sequence", Field("\x1b[31mred\x1b[0m"), "red"},
		{"console strips escapes and keeps newlines", string(Console([]byte("a\x1b[2Jb\nc"))), "ab\nc"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, tc.got)
		})
	}
}
