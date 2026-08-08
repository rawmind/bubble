package readout

import (
	"regexp"
	"strings"
)

var consoleEscape = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)|\x1b[@-Z\\\\-_]")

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

func Field(s string) string {
	return string(Console([]byte(s)))
}

func Inline(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' {
			return ' '
		}
		return r
	}, Field(s))
}
