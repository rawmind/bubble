package preset

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
)

// nameRe is the preset-identity charset. Identity is compared as exact bytes:
// no case folding and no Unicode normalization, so `Claude-Code` is not
// `claude-code` and neither is any decomposed spelling of either. The value is
// rendered into Dockerfile instruction positions and into script filenames, so
// it is deliberately narrower than "anything without a newline".
var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// pathCharsetRe is the charset allowlist for every preset-authored path —
// `mounts[].path` and every `path:` (PATH) entry. It is the second half of the
// T-19-01 mitigation: plan 19-01's POSIX single-quote escaper keeps a path from
// breaking out of the `sudo sh -c` script it is interpolated into, and this
// allowlist keeps `$`, backticks, `;`, quotes, backslashes and whitespace from
// reaching that script generator in the first place. Neither half alone is the
// mitigation.
//
// It also makes the containment check below normalization-proof. Because every
// byte must be ASCII and drawn from [A-Za-z0-9._/-] (plus '_', which is inert
// in every shell and ordinary in real directory names), no NFC/NFD/NFKC/NFKD
// form of any non-ASCII input survives to be normalized later into a `..`
// segment the containment check never saw. That is why the allowlist runs
// BEFORE any path reasoning, not after.
//
// It subsumes the `\n`/`\r` ban that values bound for a Dockerfile instruction
// position require (T-19-02).
var pathCharsetRe = regexp.MustCompile(`^[_A-Za-z0-9._/-]+$`)

// sandboxNameRe is nameRe's charset with a wider cap. It exists because a
// sandbox name is machine-generated as "bubble-<slug≤20>-<16 hex>" (naming.
// NameWithPostfix) — up to 44 bytes, well past nameRe's 32 — but is used the
// same way: as one segment of a path bubble owns. Same allowed bytes, same
// leading-character rule; only the length differs, and reusing nameRe here
// would reject every real sandbox name.
var sandboxNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// ValidateRunUser rejects a run user that could widen the credential-path
// containment root. bubble owns the "/home/<run-user>/" prefix (D-33), so a
// malformed run user would silently move the root that every preset path is
// checked against.
func ValidateRunUser(runUser string) error {
	if !nameRe.MatchString(runUser) {
		return fmt.Errorf("bubble: error: run user %q is not a valid identifier; refusing to use it as the credential-path root", runUser)
	}
	return nil
}

// ValidateSandboxName rejects a sandbox name that could widen the shared-VM
// credential root. In shared mode presetVMPathFor builds
// "/home/<run-user>/credentials/<sandbox-name>/<rel>", so the sandbox name is a
// peer segment of the very root that provides per-project credential isolation
// (D-20, T-19-08) — and config.New guards it far more weakly than the run user
// beside it, rejecting only a path separator and "..", which lets ".", a
// newline or a shell metacharacter through.
func ValidateSandboxName(name string) error {
	if !sandboxNameRe.MatchString(name) {
		return fmt.Errorf("bubble: error: sandbox name %q is not a valid identifier; refusing to use it as a credential-namespace segment", name)
	}
	return nil
}

// Validate applies the full preset contract to a decoded document. It is the
// same validator for a built-in and for a user-authored file (D-01): a
// built-in that could not be authored by a user would make the built-ins
// useless as worked examples.
//
// runUser may be empty at resolution time, when no prefix is being applied
// yet; pass the real run user wherever "/home/<run-user>/" is about to be
// prepended.
//
// Every offender is aggregated into one error rather than failing on the
// first, mirroring the compose preflight: a preset author should see all the
// faults at once.
//
// install:/verify: script bodies are deliberately NOT inspected. D-24 is
// explicit that they are shell and only the build can judge them; a syntactic
// once-over here would advertise a guarantee this phase does not make.
func Validate(p Preset, runUser string) error {
	var offenders []string

	// 7. The containment root itself, first — every path check below reasons
	// relative to it.
	if runUser != "" {
		if err := ValidateRunUser(runUser); err != nil {
			offenders = append(offenders, fmt.Sprintf("run user %q is not a valid identifier", runUser))
		}
	}

	// 1. Identity.
	switch {
	case strings.TrimSpace(p.Name) == "":
		offenders = append(offenders, "name: is missing — every preset must declare a name")
	case !nameRe.MatchString(p.Name):
		offenders = append(offenders, fmt.Sprintf("name %q is not a valid preset identifier (want %s)", p.Name, nameRe.String()))
	}

	// 2. Substance.
	if strings.TrimSpace(p.Install) == "" && len(p.Mounts) == 0 {
		offenders = append(offenders, "declares neither install: nor mounts: — a preset must ask the sandbox for at least one of them")
	}

	// 3/4/5. Mounts.
	for i, m := range p.Mounts {
		where := fmt.Sprintf("mounts[%d]", i)

		switch strings.TrimSpace(m.Kind) {
		case "dir":
			if m.Init != "" {
				offenders = append(offenders, fmt.Sprintf("%s: init: is only meaningful for kind: file", where))
			}
		case "file":
			// init: "" is legal here and seeds a zero-byte file.
		case "":
			offenders = append(offenders, fmt.Sprintf("%s: kind: is missing (want dir or file)", where))
		default:
			offenders = append(offenders, fmt.Sprintf("%s: kind %q is not dir or file", where, m.Kind))
		}

		offenders = append(offenders, modeOffenders(where, m.Mode)...)
		offenders = append(offenders, pathOffenders(where+" path", m.Path)...)
	}

	// 6. PATH entries obey rules 4 and 5 too — they are rendered into an ENV
	// instruction and are exactly as dangerous as a mount path.
	for i, entry := range p.Path {
		offenders = append(offenders, pathOffenders(fmt.Sprintf("path[%d]", i), entry)...)
	}

	if len(offenders) == 0 {
		return nil
	}

	ref := p.SourceRef()
	if ref == "" {
		ref = p.Name
	}
	var b strings.Builder
	fmt.Fprintf(&b, "bubble: error: preset %q is not valid. Fix these before retrying:\n", ref)
	for _, line := range offenders {
		fmt.Fprintf(&b, "  • %s\n", line)
	}
	b.WriteString("→ fix the preset and retry")
	return fmt.Errorf("%s", b.String())
}

// modeOffenders is the preset-author-facing voice of parseMountMode. The rules
// live there and only there: this function decides nothing, it only phrases the
// answer with a `mounts[i]:` prefix and an example. Keeping the rules in one
// place is what stops the two from drifting the way they had — modeOffenders
// capping at 0777 while ParsedMode, the parser that actually feeds `mkdir -p -m`
// and `chmod`, took anything that fit in 32 bits.
func modeOffenders(where, mode string) []string {
	_, err := parseMountMode(mode)
	return explainModeOffenders(where, mode, err)
}

// explainModeOffenders is modeOffenders' phrasing, split out for the same reason
// as Mount.explainMode: the default branch is otherwise unreachable and would
// therefore be untestable.
func explainModeOffenders(where, mode string, err error) []string {
	switch {
	case errors.Is(err, errModeMissing):
		return []string{fmt.Sprintf("%s: mode: is missing (quote it, e.g. mode: \"0700\")", where)}
	case errors.Is(err, errModeNotOctal):
		return []string{fmt.Sprintf("%s: mode %q is not an octal file mode (e.g. \"0700\")", where, mode)}
	case errors.Is(err, errModeTooHigh):
		return []string{fmt.Sprintf("%s: mode %q is above 0777 and is not a file permission", where, mode)}
	case err != nil:
		// The same closed switch as ParsedMode, for the same reason: falling
		// through to `return nil` reports NO offenders, so Validate would pass a
		// preset whose mode the parser could not make sense of. Both halves used
		// to fail open, in the same direction.
		return []string{fmt.Sprintf("%s: mode %q is not usable: %v", where, mode, err)}
	}
	return nil
}

// pathOffenders applies check 4 (charset) and then check 5 (containment) to
// one preset-authored path. The order is load-bearing — see pathCharsetRe.
func pathOffenders(what, value string) []string {
	if value == "" {
		return []string{fmt.Sprintf("%s is empty", what)}
	}

	// 4. Charset allowlist. Runs first: everything below reasons about path
	// segments, and reasoning about bytes we have not vetted is exactly how a
	// normalization-blind bypass gets in.
	if !pathCharsetRe.MatchString(value) {
		return []string{fmt.Sprintf("%s %q contains a byte outside the allowed set [A-Za-z0-9._/-] (plus _); preset paths are plain ASCII", what, value)}
	}

	// 5. Containment, home-relative (D-33). bubble owns the /home/<run-user>/
	// prefix, so `..` and a leading `/` are the only escape vectors — there is
	// no absolute path to reconstruct and prefix-test.
	var out []string
	if strings.HasPrefix(value, "/") {
		out = append(out, fmt.Sprintf("%s %q is absolute; preset paths are relative to the run user's home and can never name a host path", what, value))
	}
	for _, seg := range strings.Split(value, "/") {
		if seg == ".." {
			out = append(out, fmt.Sprintf("%s %q contains a %q segment and would escape the run user's home", what, value, ".."))
			break
		}
	}
	if len(out) == 0 {
		// Slash-only guest semantics: these are paths inside the Linux VM, and
		// the host may be macOS — so `path`, never `filepath`.
		switch cleaned := path.Clean(value); {
		case cleaned == "", cleaned == ".", cleaned == "..",
			strings.HasPrefix(cleaned, "/"), strings.HasPrefix(cleaned, "../"):
			out = append(out, fmt.Sprintf("%s %q does not name anything inside the run user's home", what, value))
		}
	}
	return out
}

// HoistPaths flattens every preset's `path:` entries in selection order with
// first-wins dedup (D-02/D-11). The result is deterministic and stable, never
// sorted: selection order is layer order, and the PATH a user gets must follow
// the order they asked for.
//
// This is the single implementation of that rule — the Dockerfile renderer
// calls it rather than repeating it.
func HoistPaths(presets []Preset) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range presets {
		for _, entry := range p.Path {
			e := strings.TrimSpace(entry)
			if e == "" || seen[e] {
				continue
			}
			seen[e] = true
			out = append(out, e)
		}
	}
	return out
}
