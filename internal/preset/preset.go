// Package preset models a named, declarative bundle of credential mounts and
// image install steps. A preset is a YAML document; built-ins are embedded in
// the binary and use the exact same schema as a user-authored file, so a
// built-in is a readable worked example of a user preset (D-01).
package preset

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// ErrEmptyDocument marks a preset source that parsed to nothing — a zero-byte
// file, or a document that is only comments. It exists so callers report "this
// preset is empty" rather than leaking io.EOF at a user.
var ErrEmptyDocument = errors.New("preset document is empty")

//go:embed builtin/*.yaml
var builtinFS embed.FS

const builtinDir = "builtin"

// Mount is one credential/config path a preset persists in the VM and
// bind-mounts into the container. Path is home-relative (D-33): bubble owns the
// "/home/<run-user>/" prefix, so a preset can never name a host path (D-18).
type Mount struct {
	Path string `yaml:"path"`
	Kind string `yaml:"kind"`
	Mode string `yaml:"mode"`
	Init string `yaml:"init"`
}

// Mode faults, as sentinels, so the one parser below can serve two callers with
// two different voices: ParsedMode speaks to whoever is consuming a mount, and
// validate.go's modeOffenders speaks to the preset author with a `mounts[i]:`
// prefix and an example. Two spellings of the message, one set of rules — which
// is the whole point: the previous split let modeOffenders reject `v > 0o777`
// while ParsedMode, the parser that actually feeds `mkdir -p -m` and `chmod`,
// accepted anything that fit in 32 bits and would have passed "4755" straight
// through to a setuid credential directory.
var (
	errModeMissing  = errors.New("mode is missing")
	errModeNotOctal = errors.New("mode is not an octal file mode")
	errModeTooHigh  = errors.New("mode is above 0777")
)

// parseMountMode is the single authority on what a legal mount mode is. Mode is
// a quoted YAML string parsed as base-8, sidestepping YAML 1.2's octal
// ambiguity, and capped at 0777: the setuid/setgid/sticky bits are not file
// permissions and have no business on a credential path.
func parseMountMode(mode string) (int, error) {
	s := strings.TrimSpace(mode)
	if s == "" {
		return 0, errModeMissing
	}
	v, err := strconv.ParseUint(s, 8, 32)
	if err != nil {
		return 0, errModeNotOctal
	}
	if v > 0o777 {
		return 0, errModeTooHigh
	}
	return int(v), nil
}

// ParsedMode returns the octal permission bits declared by Mode.
func (m Mount) ParsedMode() (int, error) {
	return m.explainMode(parseMountMode(m.Mode))
}

// explainMode is ParsedMode's phrasing of parseMountMode's answer, split out so
// the closed switch below can be exercised with an error parseMountMode does not
// produce today. The default branch is the point of the split.
func (m Mount) explainMode(v int, err error) (int, error) {
	switch {
	case errors.Is(err, errModeMissing):
		return 0, fmt.Errorf("bubble: error: mount %q has no mode", m.Path)
	case errors.Is(err, errModeNotOctal):
		return 0, fmt.Errorf("bubble: error: mount %q has invalid octal mode %q", m.Path, m.Mode)
	case errors.Is(err, errModeTooHigh):
		return 0, fmt.Errorf("bubble: error: mount %q mode %q is above 0777 and is not a file permission", m.Path, m.Mode)
	case err != nil:
		// Not reachable today — parseMountMode returns only the three sentinels
		// above. It is here because the alternative is failing OPEN on the one
		// field whose whole job is a permission bit: an unmatched error fell
		// through to `return v, nil`, and v is 0 on every error path, so a fourth
		// sentinel would silently put `mkdir -p -m 0000` and `chmod 0000` on a
		// credential path with no error to notice.
		return 0, fmt.Errorf("bubble: error: mount %q has unusable mode %q: %w", m.Path, m.Mode, err)
	}
	return v, nil
}

// Preset is a resolved preset document plus the provenance needed to hash it.
type Preset struct {
	Name    string   `yaml:"name"`
	Mounts  []Mount  `yaml:"mounts"`
	Path    []string `yaml:"path"`
	Install string   `yaml:"install"`
	Verify  string   `yaml:"verify"`

	sourceRef   string
	sourceBytes []byte
}

// SourceRef is the built-in name or resolved absolute path this preset came
// from. It is what the image-built marker's selection line records (D-07).
func (p Preset) SourceRef() string { return p.sourceRef }

// SourceBytes is the exact document bytes, never a re-marshal — the hash input
// that makes D-16 literal.
func (p Preset) SourceBytes() []byte { return p.sourceBytes }

// New builds a Preset with explicit provenance. It exists so tests and future
// loaders can construct presets without going through the decoder.
func New(name string, mounts []Mount, pathEntries []string, install, verify, sourceRef string, sourceBytes []byte) Preset {
	return Preset{
		Name:        name,
		Mounts:      mounts,
		Path:        pathEntries,
		Install:     install,
		Verify:      verify,
		sourceRef:   sourceRef,
		sourceBytes: sourceBytes,
	}
}

// Decode parses a preset document strictly: unknown fields are rejected, so a
// typo in a user preset is an error rather than a silently ignored key (D-24).
func Decode(data []byte, sourceRef string) (Preset, error) {
	var p Preset
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&p); err != nil {
		if errors.Is(err, io.EOF) {
			return Preset{}, fmt.Errorf("bubble: error: preset %q is empty: %w", sourceRef, ErrEmptyDocument)
		}
		return Preset{}, fmt.Errorf("bubble: error: could not parse preset %q: %w", sourceRef, err)
	}
	p.sourceRef = sourceRef
	p.sourceBytes = append([]byte(nil), data...)
	return p, nil
}

// BuiltinNames lists the embedded preset names, sorted.
func BuiltinNames() []string {
	entries, err := fs.ReadDir(builtinFS, builtinDir)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		names = append(names, strings.TrimSuffix(e.Name(), path.Ext(e.Name())))
	}
	sort.Strings(names)
	return names
}

// LoadBuiltin decodes the embedded preset with the given name.
func LoadBuiltin(name string) (Preset, error) {
	data, err := builtinFS.ReadFile(builtinDir + "/" + name + ".yaml")
	if err != nil {
		return Preset{}, fmt.Errorf("bubble: error: unknown preset %q (built-ins: %s)", name, strings.Join(BuiltinNames(), ", "))
	}
	p, err := Decode(data, name)
	if err != nil {
		return Preset{}, err
	}
	if p.Name != name {
		return Preset{}, fmt.Errorf("bubble: error: built-in preset %q declares name %q", name, p.Name)
	}
	if err := Validate(p, ""); err != nil {
		return Preset{}, err
	}
	return p, nil
}

// LoadFile reads, strictly decodes and fully validates a user-authored preset
// file at an already-resolved path. A user file gets no weaker check than a
// built-in — there is one loader and one validator (D-01), and this is the
// boundary where input bubble did not author enters the process.
func LoadFile(resolved string) (Preset, error) {
	info, err := os.Stat(resolved)
	if err != nil {
		return Preset{}, fmt.Errorf("bubble: error: cannot read preset %q: %w", resolved, err)
	}
	if info.IsDir() {
		return Preset{}, fmt.Errorf("bubble: error: preset path %q is a directory, not a preset file", resolved)
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return Preset{}, fmt.Errorf("bubble: error: cannot read preset %q: %w", resolved, err)
	}
	p, err := Decode(data, resolved)
	if err != nil {
		return Preset{}, err
	}
	if err := Validate(p, ""); err != nil {
		return Preset{}, err
	}
	return p, nil
}

// IsPathForm decides whether a --preset value names a file or a built-in.
// The rule, stated once here because it is otherwise ambiguous: a value is a
// path if it contains "/" or the OS path separator, or if it ends in .yaml or
// .yml; otherwise it is a built-in name.
func IsPathForm(arg string) bool {
	if strings.ContainsAny(arg, "/"+string(os.PathSeparator)) {
		return true
	}
	switch strings.ToLower(filepath.Ext(arg)) {
	case ".yaml", ".yml":
		return true
	}
	return false
}

func Resolve(cwd string, args []string) ([]Preset, error) {
	if len(args) == 0 {
		return nil, nil
	}

	presets := make([]Preset, 0, len(args))
	firstArg := map[string]string{}
	firstPos := map[string]int{}

	for i, raw := range args {
		arg := strings.TrimSpace(raw)
		if arg == "" {
			return nil, fmt.Errorf("bubble: error: --preset argument %d is empty", i+1)
		}
		// D-31: the image-built marker joins the resolved selection with ", "
		// and `bubble status` splits it back out, so a literal comma anywhere
		// in a token would make that round trip ambiguous.
		if strings.Contains(arg, ",") {
			return nil, fmt.Errorf("bubble: error: --preset value %q must not contain a comma; repeat --preset instead", raw)
		}
		if bad := MarkerLineBreaker(arg); bad != "" {
			return nil, fmt.Errorf("bubble: error: --preset value %q must not contain %s; it would forge a line boundary in the image-built marker", raw, bad)
		}

		var (
			p   Preset
			err error
		)
		if IsPathForm(arg) {
			resolved := arg
			if !filepath.IsAbs(resolved) {
				resolved = filepath.Join(cwd, resolved)
			}
			if strings.Contains(resolved, ",") {
				return nil, fmt.Errorf("bubble: error: --preset value %q resolves to %q, which contains a comma; preset paths may not contain a comma", raw, resolved)
			}
			if bad := MarkerLineBreaker(resolved); bad != "" {
				return nil, fmt.Errorf("bubble: error: --preset value %q resolves to %q, which contains %s; it would forge a line boundary in the image-built marker", raw, resolved, bad)
			}
			p, err = LoadFile(resolved)
		} else {
			p, err = loadBuiltinForArg(cwd, arg)
		}
		if err != nil {
			return nil, err
		}

		// D-11: identity is the decoded name: field, not the CLI argument
		// string, so a vendored file declaring `name: claude-code` collides
		// with the built-in loudly instead of shadowing it (T-19-13).
		if prev, dup := firstArg[p.Name]; dup {
			return nil, fmt.Errorf(
				"bubble: error: preset %q is selected twice: argument %d (%s) and argument %d (%s); each preset may appear once",
				p.Name, firstPos[p.Name]+1, prev, i+1, raw)
		}
		firstArg[p.Name] = raw
		firstPos[p.Name] = i
		presets = append(presets, p)
	}

	// Host-side, before ensureVM: a path collision is a selection error and the
	// user should hear about it without waiting for a VM.
	if err := CheckMountPathConflicts(presets); err != nil {
		return nil, err
	}
	return presets, nil
}

// MarkerLineBreaker names the character in s that would forge a line boundary
// in the image-built marker, or "" when there is none.
//
// renderMarker writes exactly four "\n"-joined lines and markerLine reads them
// back POSITIONALLY. Resolve guarded that round trip against "," (D-31) but not
// against "\n" — and a macOS filename may legitimately contain one, so
// `bubble shell --preset $'./my\npreset.yaml'` wrote a FIVE-line marker: line 3
// truncated mid-path, line 4 the path's tail instead of the Dockerfile path, and
// the real Dockerfile path on a line nobody reads. hydrateFromMarker then set
// cfg.DockerfilePath to garbage and `bubble status` reported a wrong or
// permanently-"unknown" `Marker current`.
//
// It is exported because cfg.DockerfilePath is marker line 4 and reaches it
// through a different door (cli/shell.go's -f handling), and one rule for one
// property beats two spellings of it.
func MarkerLineBreaker(s string) string {
	switch {
	case strings.Contains(s, "\n"):
		return "a newline"
	case strings.Contains(s, "\r"):
		return "a carriage return"
	}
	return ""
}

// CheckMountPathConflicts refuses a selection in which two presets — or one
// preset twice — claim the same mounts[].path. Resolve dedupes by preset
// identity, which says nothing about the paths those presets ask for, and every
// outcome of a collision is silent or opaque:
//
//   - two dir mounts on one path with different modes: the second
//     `mkdir -p -m` is a no-op on an existing directory, so the FIRST preset's
//     mode silently wins;
//   - a dir in one preset and a file in another: mkdir creates the directory,
//     `[ ! -f <dir> ]` is then true, the redirect fails and `set -e` aborts the
//     launch as "Failed to prepare sandbox credential paths";
//   - either way buildContainerRunArgs emits two `-v` entries with the same
//     container destination, which nerdctl rejects or resolves last-wins.
//
// TestBuiltins_ReproduceLegacyHardcodedBehavior asserts the two built-ins do not
// collide; this is the same rule for the user presets where the hazard lives.
func CheckMountPathConflicts(presets []Preset) error {
	claimedBy := map[string]string{}
	for _, p := range presets {
		ref := p.SourceRef()
		if ref == "" {
			ref = p.Name
		}
		for _, m := range p.Mounts {
			mountPath := strings.TrimSpace(m.Path)
			if mountPath == "" {
				continue // an empty path is Validate's offender to report, not this one's
			}
			prev, dup := claimedBy[mountPath]
			switch {
			case dup && prev == ref:
				return fmt.Errorf("bubble: error: preset %q declares mount path %q twice; each path may be claimed once", ref, mountPath)
			case dup:
				return fmt.Errorf("bubble: error: presets %q and %q both declare mount path %q; each path may be claimed once — drop one of them or edit the preset", prev, ref, mountPath)
			}
			claimedBy[mountPath] = ref
		}
	}
	return nil
}

// loadBuiltinForArg loads a bare-name selection, adding the one hint that
// covers the most likely user mistake: a preset file of that name sitting in
// cwd, which the caller meant to select with a "./" prefix.
func loadBuiltinForArg(cwd, name string) (Preset, error) {
	if !slices.Contains(BuiltinNames(), name) {
		err := fmt.Errorf("bubble: error: unknown preset %q (built-ins: %s)", name, strings.Join(BuiltinNames(), ", "))
		if _, statErr := os.Stat(filepath.Join(cwd, name)); statErr == nil {
			return Preset{}, fmt.Errorf("%w; a file named %q exists here — select a preset file by path, e.g. --preset ./%s", err, name, name)
		}
		return Preset{}, err
	}
	return LoadBuiltin(name)
}
