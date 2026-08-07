package preset

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// modeOffenders rejected v > 0o777, but ParsedMode — the parser MountSetFor
// actually uses to produce the %04o argument to `mkdir -p -m` and
// `chmod` — accepted anything that fit in 32 bits. "4755" (setuid) and "2755"
// (setgid) therefore parsed cleanly, and the only thing keeping a setuid
// credential directory out was that Validate happened to have run first.
func TestMountMode_TheTwoParsersAgree(t *testing.T) {
	cases := []struct {
		mode string
		want int
		ok   bool
	}{
		{"0700", 0o700, true},
		{"0600", 0o600, true},
		{"755", 0o755, true},
		{"777", 0o777, true},
		{"0", 0, true},

		{"4755", 0, false}, // setuid
		{"2755", 0, false}, // setgid
		{"1777", 0, false}, // sticky
		{"7777", 0, false},
		{"", 0, false},
		{"  ", 0, false},
		{"0899", 0, false}, // not octal
		{"rwx", 0, false},
		{"-1", 0, false},
	}

	for _, tc := range cases {
		t.Run("mode "+tc.mode, func(t *testing.T) {
			got, err := Mount{Path: ".x", Mode: tc.mode}.ParsedMode()
			offenders := modeOffenders("mounts[0]", tc.mode)

			if tc.ok {
				require.NoError(t, err)
				require.Equal(t, tc.want, got)
				require.Empty(t, offenders, "the validator must accept exactly what ParsedMode accepts")
				return
			}
			require.Error(t, err, "ParsedMode is what feeds mkdir -p -m and chmod; it must reject this itself")
			require.Contains(t, err.Error(), "bubble: error:")
			require.NotEmpty(t, offenders, "the validator must reject exactly what ParsedMode rejects")
		})
	}
}

// The setuid case end to end: a mode above 0777 must never reach the %04o
// argument of `mkdir -p -m`, whichever door the preset came through.
func TestMountMode_SetuidNeverParses(t *testing.T) {
	for _, mode := range []string{"4755", "2755", "6755", "1777"} {
		_, err := Mount{Path: ".claude", Mode: mode}.ParsedMode()
		require.Error(t, err, "%q must not reach mkdir -p -m", mode)
		require.True(t, strings.Contains(err.Error(), "above 0777"),
			"the error should say why: %v", err)
	}
}

// Both consumers of the single-authority parser dispatched on three sentinels
// with no default. An error outside that set fell through — ParsedMode
// to `return v, nil` (and v is 0 on every error path, so `mkdir -p -m 0000` and
// `chmod 0000` reach a credential path), modeOffenders to `return nil` (so
// Validate passes the preset). Both halves failed OPEN, in the same direction,
// on the one field whose entire job is a permission bit.
//
// parseMountMode returns only the three sentinels today, so the guard is
// exercised through the phrasing seam directly — which is the only way to
// exercise it at all, and the reason that seam exists.
func TestMountMode_AnUnrecognisedParserErrorFailsClosed(t *testing.T) {
	fourth := errors.New("a sentinel a later refactor added")

	t.Run("ParsedMode", func(t *testing.T) {
		v, err := Mount{Path: ".claude", Mode: "0700"}.explainMode(0, fourth)
		require.Error(t, err, "an unrecognised parser error must not read as success")
		require.Equal(t, 0, v)
		require.Contains(t, err.Error(), "bubble: error:")
		require.Contains(t, err.Error(), ".claude")
		require.ErrorIs(t, err, fourth, "the cause must survive for whoever has to debug it")
	})

	t.Run("modeOffenders", func(t *testing.T) {
		got := explainModeOffenders("mounts[0]", "0700", fourth)
		require.Len(t, got, 1, "an unrecognised parser error must be reported, not swallowed")
		require.Contains(t, got[0], "mounts[0]")
		require.Contains(t, got[0], fourth.Error())
	})

	// The three known sentinels keep their own voice — the default branch must
	// not have swallowed them.
	t.Run("the known sentinels still phrase themselves", func(t *testing.T) {
		for _, tc := range []struct {
			err  error
			want string
		}{
			{errModeMissing, "has no mode"},
			{errModeNotOctal, "invalid octal mode"},
			{errModeTooHigh, "above 0777"},
		} {
			_, err := Mount{Path: ".claude", Mode: "x"}.explainMode(0, tc.err)
			require.ErrorContains(t, err, tc.want)
		}
	})

	// And a mode that parses cleanly still comes back.
	t.Run("a good mode is unaffected", func(t *testing.T) {
		v, err := Mount{Path: ".claude", Mode: "0700"}.ParsedMode()
		require.NoError(t, err)
		require.Equal(t, 0o700, v)
		require.Nil(t, modeOffenders("mounts[0]", "0700"))
	})
}
