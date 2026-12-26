package vm

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"bubble/internal/config"
	"bubble/internal/readout"
)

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

func quotedRefs(refs []string) string {
	if len(refs) == 0 {
		return "none"
	}
	return "`" + strings.Join(refs, ", ") + "`"
}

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

const buildNoticeFirst = "bubble: building the sandbox image (this can take a few minutes; no output appears until it finishes)..."
const rebuildNoticeGeneric = "bubble: rebuilding sandbox image after an update (this can take a few minutes; no output appears until it finishes)..."
const rebuildNoticeDropAll = "bubble: warning: this rebuild REMOVES all tool presets from the sandbox — the current image was built with %s and this launch named no --preset.\n" +
	"bubble: the new image installs no agent tooling and mounts no credential paths. Your credentials are not deleted — they stay in the VM and return as soon as you select the preset again.\n" +
	"bubble: to keep the tooling, interrupt now with Ctrl-C and re-run this command with %s added.\n" +
	"bubble: rebuilding sandbox image without any preset (this can take a few minutes; no output appears until it finishes)..."
const rebuildNoticeChanged = "bubble: rebuilding sandbox image — preset selection changed from %s to %s (this can take a few minutes; no output appears until it finishes)..."
const rebuildNoticeDropSome = "bubble: warning: this rebuild drops from the sandbox: %s — re-run with %s added to keep them.\n"

func imageNotice(cfg config.Config, announceSelection bool) string {
	if _, err := os.Stat(cfg.ImageBuiltMarkerPath()); errors.Is(err, os.ErrNotExist) {
		return buildNoticeFirst
	}
	prior, known := markerSelectionRefs(cfg)
	return rebuildNotice(prior, known && announceSelection, selectionRefs(cfg.Presets))
}

func rebuildNotice(prior []string, priorKnown bool, next []string) string {
	switch {
	case !priorKnown:
		return rebuildNoticeGeneric
	case slices.Equal(prior, next):
		return rebuildNoticeGeneric
	case len(prior) > 0 && len(next) == 0:
		return fmt.Sprintf(rebuildNoticeDropAll, quotedRefs(prior), presetFlagArgs(prior))
	default:
		changed := fmt.Sprintf(rebuildNoticeChanged, quotedRefs(prior), quotedRefs(next))
		dropped := droppedRefs(prior, next)
		if len(dropped) == 0 {
			return changed
		}
		return fmt.Sprintf(rebuildNoticeDropSome, quotedRefs(dropped), presetFlagArgs(dropped)) + changed
	}
}

func droppedRefs(prior, next []string) []string {
	var dropped []string
	for _, ref := range prior {
		if !slices.Contains(next, ref) {
			dropped = append(dropped, ref)
		}
	}
	return dropped
}
