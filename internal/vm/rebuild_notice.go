package vm

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"bubble/internal/config"
	"bubble/internal/readout"
)

// markerSelectionRefs reads the preset selection the CURRENT image was built
// from, off marker line 3, so a rebuild can say what it is about to change.
//
// It must be called BEFORE buildImage, which overwrites the marker.
//
// known=false means "there is nothing trustworthy to compare against" and is
// the quiet degradation for a missing, legacy two-line, truncated, or otherwise
// malformed marker. There is deliberately no error return: an unreadable marker
// must never turn a launch into a failure, it just falls back to today's
// generic wording.
//
// Line 3 is sanitized with readout.Inline BEFORE it is split, which is what
// stops an escape sequence or a tab in a hand-edited marker from reaching
// stderr (T-19-17 / T-19-9-01). This is the same sanitizer `bubble status`
// runs the same line through.
func markerSelectionRefs(cfg config.Config) (refs []string, known bool) {
	data, err := os.ReadFile(cfg.ImageBuiltMarkerPath())
	if err != nil {
		return nil, false
	}

	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) < markerLineCount {
		return nil, false
	}

	return parseSelectionLine(readout.Inline(markerLine(data, markerLineSelection))), true
}

// quotedRefs renders a selection for prose: backtick-wrapped, or the bare word
// `none` for the empty selection, so "no presets" reads as a word rather than
// as an empty pair of backticks.
func quotedRefs(refs []string) string {
	if len(refs) == 0 {
		return "none"
	}
	return "`" + strings.Join(refs, ", ") + "`"
}

// presetFlagSafe is the charset a source ref may use bare inside the
// copy-pasteable re-run hint. It is deliberately narrow: the hint is a shell
// command line assembled from marker-derived text, so anything outside this set
// is single-quoted instead (T-19-9-02).
func presetFlagSafe(ref string) bool {
	if ref == "" {
		return false
	}
	for _, r := range ref {
		switch {
		case r >= 'A' && r <= 'Z',
			r >= 'a' && r <= 'z',
			r >= '0' && r <= '9',
			r == '.', r == '_', r == '/', r == '@', r == ':', r == '+', r == '-':
		default:
			return false
		}
	}
	return true
}

// presetFlagArgs renders refs as the `--preset` flags needed to select them
// again, shell-quoting any ref the user could not paste verbatim.
func presetFlagArgs(refs []string) string {
	args := make([]string, 0, len(refs))
	for _, ref := range refs {
		if presetFlagSafe(ref) {
			args = append(args, "--preset "+ref)
			continue
		}
		args = append(args, "--preset "+shellSingleQuote(ref))
	}
	return strings.Join(args, " ")
}

// rebuildNoticeGeneric is the wording every rebuild used to get, and the
// wording every rebuild whose cause is NOT a selection change still gets: a
// marker-version bump, an edited preset file, a changed Dockerfile. Preserved
// byte-for-byte.
const rebuildNoticeGeneric = "bubble: rebuilding sandbox image after an update (this can take a few minutes; no output appears until it finishes)..."

// rebuildNoticeDropAll is the loud case: a launch that named no --preset
// against an image that was built with some.
//
// Line 3 says "re-run this command with ... added" rather than printing a whole
// `bubble shell ...` line on purpose — the user's launch may also carry
// --shared or -f, and a fabricated full command would silently drop them.
const rebuildNoticeDropAll = "bubble: warning: this rebuild REMOVES all tool presets from the sandbox — the current image was built with %s and this launch named no --preset.\n" +
	"bubble: the new image installs no agent tooling and mounts no credential paths. Your credentials are not deleted — they stay in the VM and return as soon as you select the preset again.\n" +
	"bubble: to keep the tooling, interrupt now with Ctrl-C and re-run this command with %s added.\n" +
	"bubble: rebuilding sandbox image without any preset (this can take a few minutes; no output appears until it finishes)..."

// rebuildNoticeChanged reports a selection that moved without emptying.
//
// quotedRefs renders the empty selection as the bare word `none`, so this one
// format string serves both "added tooling to a bare sandbox" and "mutated an
// existing selection".
const rebuildNoticeChanged = "bubble: rebuilding sandbox image — preset selection changed from %s to %s (this can take a few minutes; no output appears until it finishes)..."

// rebuildNoticeDropSome prefixes rebuildNoticeChanged when the new selection
// loses presets the old one had. It is terminated by "\n" for exactly that.
const rebuildNoticeDropSome = "bubble: warning: this rebuild drops from the sandbox: %s — re-run with %s added to keep them.\n"

// rebuildNotice builds the line(s) printed immediately before a rebuild.
//
// It is deliberately pure and VM-free: prior selection in, incoming selection
// out, no Lima, no filesystem — so every wording case is unit-testable.
//
// D-A: this warns loudly but never prompts. A launch that aborts on non-TTY
// stdin would be a brand-new failure mode (README tells users to wrap their
// preset command in an alias or script), and the action is recoverable — the
// credentials are not deleted, only unmounted, so the cost is minutes, not
// data.
func rebuildNotice(prior []string, priorKnown bool, next []string) string {
	switch {
	case !priorKnown:
		// Nothing trustworthy to compare against.
		return rebuildNoticeGeneric

	case slices.Equal(prior, next):
		// The selection did not move; this rebuild is a marker-version bump, an
		// edited preset file, or a Dockerfile change. Those stay exactly as
		// noisy as they are today.
		return rebuildNoticeGeneric

	case len(prior) > 0 && len(next) == 0:
		// fmt.Sprintf, not string concatenation: a marker-derived ref may itself
		// contain a '%', and only an ARGUMENT is safe from re-interpretation.
		return fmt.Sprintf(rebuildNoticeDropAll, quotedRefs(prior), presetFlagArgs(prior))

	default:
		// The selection changed without emptying.
		changed := fmt.Sprintf(rebuildNoticeChanged, quotedRefs(prior), quotedRefs(next))
		dropped := droppedRefs(prior, next)
		if len(dropped) == 0 {
			return changed
		}
		return fmt.Sprintf(rebuildNoticeDropSome, quotedRefs(dropped), presetFlagArgs(dropped)) + changed
	}
}

// droppedRefs is the refs present in prior and absent from next, in prior's
// order.
//
// Note the asymmetry with the drop-all branch, which is deliberate: drop-all
// prints the FULL prior selection's flags because the prior order is
// unambiguously the command that restores it, whereas a partial drop prints
// only the DROPPED refs' flags — re-inserting them into a changed selection has
// no single correct position, and guessing one would be wrong more often than
// useful.
func droppedRefs(prior, next []string) []string {
	var dropped []string
	for _, ref := range prior {
		if !slices.Contains(next, ref) {
			dropped = append(dropped, ref)
		}
	}
	return dropped
}
