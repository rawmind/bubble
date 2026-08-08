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

var ErrEmptyDocument = errors.New("preset document is empty")

//go:embed builtin/*.yaml
var builtinFS embed.FS

const builtinDir = "builtin"

type Mount struct {
	Path string `yaml:"path"`
	Kind string `yaml:"kind"`
	Mode string `yaml:"mode"`
	Init string `yaml:"init"`
}

var (
	errModeMissing  = errors.New("mode is missing")
	errModeNotOctal = errors.New("mode is not an octal file mode")
	errModeTooHigh  = errors.New("mode is above 0777")
)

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

func (m Mount) ParsedMode() (int, error) {
	return m.explainMode(parseMountMode(m.Mode))
}

func (m Mount) explainMode(v int, err error) (int, error) {
	switch {
	case errors.Is(err, errModeMissing):
		return 0, fmt.Errorf("bubble: error: mount %q has no mode", m.Path)
	case errors.Is(err, errModeNotOctal):
		return 0, fmt.Errorf("bubble: error: mount %q has invalid octal mode %q", m.Path, m.Mode)
	case errors.Is(err, errModeTooHigh):
		return 0, fmt.Errorf("bubble: error: mount %q mode %q is above 0777 and is not a file permission", m.Path, m.Mode)
	case err != nil:
		return 0, fmt.Errorf("bubble: error: mount %q has unusable mode %q: %w", m.Path, m.Mode, err)
	}
	return v, nil
}

type Preset struct {
	Name    string   `yaml:"name"`
	Mounts  []Mount  `yaml:"mounts"`
	Path    []string `yaml:"path"`
	Install string   `yaml:"install"`
	Verify  string   `yaml:"verify"`

	sourceRef   string
	sourceBytes []byte
}

func (p Preset) SourceRef() string { return p.sourceRef }

func (p Preset) SourceBytes() []byte { return p.sourceBytes }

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

		if prev, dup := firstArg[p.Name]; dup {
			return nil, fmt.Errorf(
				"bubble: error: preset %q is selected twice: argument %d (%s) and argument %d (%s); each preset may appear once",
				p.Name, firstPos[p.Name]+1, prev, i+1, raw)
		}
		firstArg[p.Name] = raw
		firstPos[p.Name] = i
		presets = append(presets, p)
	}

	if err := CheckMountPathConflicts(presets); err != nil {
		return nil, err
	}
	return presets, nil
}

func MarkerLineBreaker(s string) string {
	switch {
	case strings.Contains(s, "\n"):
		return "a newline"
	case strings.Contains(s, "\r"):
		return "a carriage return"
	}
	return ""
}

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
				continue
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
