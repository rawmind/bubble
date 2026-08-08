// Package readout owns the sanitization rules for anything bubble prints to a
// terminal readout. It is a stdlib-only leaf package so that both internal/cli
// (which renders `bubble status` / `bubble ls`) and internal/vm (which prints
// marker-derived rebuild notices) can share one spelling of each rule —
// internal/vm cannot import internal/cli, since cli already imports vm.
//
// The rules moved here rather than being duplicated for the same reason
// preset.MarkerLineBreaker was exported: one rule for one property beats two
// spellings of it.
package readout

import (
	"regexp"
	"strings"
)

var consoleEscape = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)|\x1b[@-Z\\\\-_]")

// Console strips ANSI escape sequences and control bytes from a console body,
// keeping \n and \t because it also serves multi-line log bodies.
func Console(data []byte) []byte {
	data = consoleEscape.ReplaceAll(data, nil)
	out := make([]byte, 0, len(data))
	for _, b := range data {
		if b == '\n' || b == '\t' || (b >= 0x20 && b != 0x7f) {
			out = append(out, b)
		}
	}
	return out
}

// Field strips ANSI escapes and control bytes but deliberately KEEPS
// \t and \n, because Console also serves multi-line log bodies where
// those carry meaning. That makes it the wrong function for a tabwriter cell —
// every such call site uses Inline, and this remains as Inline's
// first half.
func Field(s string) string {
	return string(Console([]byte(s)))
}

// Inline is Field plus tab/newline flattening, for a value
// rendered into a single `Label:\tvalue` tabwriter cell.
//
// Field deliberately preserves \t and \n — it also serves multi-line
// log bodies — but either one inside a cell shifts every column on the line, so
// a hostile preset path could corrupt the whole readout (T-19-16). Plan 19-03's
// charset allowlist already makes such a path unacceptable at preflight; this
// is the defense in depth for a hand-edited marker (T-19-17).
//
// \r is not in the map: Console has already dropped it (0x0D is below
// 0x20 and is neither \n nor \t), so a case for it here could never fire and
// only suggested a second owner for a rule that has one.
func Inline(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' {
			return ' '
		}
		return r
	}, Field(s))
}
