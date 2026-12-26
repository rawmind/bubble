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
	"syscall"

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
	Copy    []Copy   `yaml:"copy"`

	sourceRef   string
	sourceBytes []byte
	mayCopy     bool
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
	p.mayCopy = true
	if err := Validate(p, ""); err != nil {
		return Preset{}, err
	}
	return p, nil
}

func LoadFile(resolved string) (Preset, error) {
	f, err := os.OpenFile(resolved, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return Preset{}, fmt.Errorf("bubble: error: cannot read preset %q: %w", resolved, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return Preset{}, fmt.Errorf("bubble: error: cannot read preset %q: %w", resolved, err)
	}
	if info.IsDir() {
		return Preset{}, fmt.Errorf("bubble: error: preset path %q is a directory, not a preset file", resolved)
	}
	if !info.Mode().IsRegular() {
		return Preset{}, fmt.Errorf("bubble: error: preset path %q is not a regular file", resolved)
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxPresetSize+1))
	if err != nil {
		return Preset{}, fmt.Errorf("bubble: error: cannot read preset %q: %w", resolved, err)
	}
	if len(data) > MaxPresetSize {
		return Preset{}, fmt.Errorf("bubble: error: preset %q is larger than %d bytes", resolved, MaxPresetSize)
	}
	p, err := Decode(data, resolved)
	if err != nil {
		return Preset{}, err
	}
	if err := p.allowCopyFrom(resolved); err != nil {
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

var WarningWriter io.Writer = os.Stderr

const MaxPresetSize = 1 << 20

var UserPresetDir = func() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".config", "bubble", "presets")
}

func IsSearchForm(arg string) bool {
	return !strings.ContainsAny(arg, "/"+string(os.PathSeparator)) && arg != "." && arg != ".."
}

func presetBaseName(arg string) (string, bool) {
	switch strings.ToLower(filepath.Ext(arg)) {
	case ".yaml", ".yml":
		return strings.TrimSuffix(arg, filepath.Ext(arg)), true
	}
	return arg, false
}

func isUserPresetDir(cwd, user string) bool {
	a, err := os.Stat(cwd)
	if err != nil {
		return false
	}
	b, err := os.Stat(user)
	return err == nil && os.SameFile(a, b)
}

var readDir = os.ReadDir

type dirNames map[string][]string

func (c dirNames) names(dir string) []string {
	if got, ok := c[dir]; ok {
		return got
	}
	var names []string
	if entries, err := readDir(dir); err == nil {
		for _, e := range entries {
			names = append(names, e.Name())
		}
	}
	if c != nil {
		c[dir] = names
	}
	return names
}

func nameOnDisk(dir, name string, cache dirNames) string {
	names := cache.names(dir)
	if slices.Contains(names, name) {
		return name
	}
	for _, n := range names {
		if strings.EqualFold(n, name) {
			return n
		}
	}
	return name
}

func hasPresetFile(dir, base string) bool {
	for _, name := range []string{base + ".yaml", base + ".yml"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			return true
		}
	}
	return false
}

func findInDir(dir, arg string) (string, error) {
	return findInDirCached(dir, arg, nil)
}

func findInDirCached(dir, arg string, cache dirNames) (string, error) {
	base, explicit := presetBaseName(arg)
	names := []string{base + ".yaml", base + ".yml"}
	if explicit {
		names = []string{arg}
	}
	var found []string
	for _, name := range names {
		candidate := filepath.Join(dir, name)
		if _, err := os.Lstat(candidate); errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			continue
		} else if err != nil {
			return "", fmt.Errorf("bubble: error: cannot look for presets in %q: %w", dir, err)
		}
		candidate = filepath.Join(dir, nameOnDisk(dir, name, cache))
		info, err := os.Stat(candidate)
		if err != nil {
			return "", fmt.Errorf("bubble: error: preset %q cannot be opened (a broken link?): %w", candidate, err)
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("bubble: error: preset %q is not a regular file", candidate)
		}
		found = append(found, candidate)
	}
	if len(found) > 1 {
		return "", fmt.Errorf("bubble: error: both %q and %q exist; name the one you mean by path", found[0], found[1])
	}
	if len(found) == 0 {
		return "", nil
	}
	return found[0], nil
}

func resolveSearchForm(cwd, raw, arg string) (Preset, error) {
	base, _ := presetBaseName(arg)
	builtin := slices.Contains(BuiltinNames(), base)
	user := UserPresetDir()
	cwdIsUser := user != "" && isUserPresetDir(cwd, user)
	local, err := findInDir(cwd, arg)
	if err != nil {
		return Preset{}, err
	}
	var mine string
	userHasName := false
	if user != "" && !cwdIsUser {
		if mine, err = findInDir(user, arg); err != nil {
			return Preset{}, err
		}
		userHasName = mine != "" || hasPresetFile(user, base)
	}
	if cwdIsUser {
		mine, local = local, ""
	}
	pick := func(other string) string {
		return fmt.Sprintf("Select the file by path (--preset ./%s) if you mean it, or rename it", filepath.Base(other))
	}
	switch {
	case local != "" && builtin:
		return Preset{}, fmt.Errorf("bubble: error: %q in the current folder has the name of the built-in preset %q; a project folder may not replace a built-in, since a cloned repo could plant one. %s", local, base, pick(local))
	case local != "" && userHasName:
		return Preset{}, fmt.Errorf("bubble: error: %q in the current folder has the name of your preset %q in %q; a project folder may not replace one of your presets, since a cloned repo could plant one. %s", local, base, user, pick(local))
	case local == "" && mine == "":
		return loadBuiltinForArg(cwd, arg)
	}
	chosen := local
	if chosen == "" {
		chosen = mine
		if builtin {
			fmt.Fprintf(WarningWriter, "bubble: warning: preset %q is in more than one place; using %q, not the built-in %q\n", arg, mine, base)
		}
	}
	p, err := loadPresetFile(raw, chosen)
	if err != nil {
		return Preset{}, err
	}
	if p.Name != base {
		return Preset{}, fmt.Errorf("bubble: error: preset file %q declares name %q; a preset selected by name must declare that name (%q)", chosen, p.Name, base)
	}
	return p, nil
}

func loadPresetFile(raw, resolved string) (Preset, error) {
	if strings.Contains(resolved, ",") {
		return Preset{}, fmt.Errorf("bubble: error: --preset value %q resolves to %q, which contains a comma; preset paths may not contain a comma", raw, resolved)
	}
	if bad := MarkerLineBreaker(resolved); bad != "" {
		return Preset{}, fmt.Errorf("bubble: error: --preset value %q resolves to %q, which contains %s; it would forge a line boundary in the image-built marker", raw, resolved, bad)
	}
	return LoadFile(resolved)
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
		if IsSearchForm(arg) {
			p, err = resolveSearchForm(cwd, raw, arg)
		} else {
			resolved := arg
			if !filepath.IsAbs(resolved) {
				resolved = filepath.Join(cwd, resolved)
			}
			p, err = loadPresetFile(raw, resolved)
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

func ResolveOutsideProject(args []string) ([]Preset, error) {
	if len(args) == 0 {
		return nil, nil
	}
	user := UserPresetDir()
	if user == "" {
		return nil, errors.New("bubble: error: could not resolve the folder of your presets")
	}
	return Resolve(user, args)
}

func Combine(first, second []Preset) ([]Preset, error) {
	combined := slices.Clone(first)
	for _, p := range second {
		if slices.ContainsFunc(first, func(q Preset) bool { return q.Name == p.Name }) {
			return nil, fmt.Errorf("bubble: error: preset %q is already part of the workspace; leave out --preset %s", p.Name, p.Name)
		}
		combined = append(combined, p)
	}
	if err := CheckMountPathConflicts(combined); err != nil {
		return nil, err
	}
	return combined, nil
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
		where := "the current folder"
		if dir := UserPresetDir(); dir != "" {
			if cwd == dir {
				where = strconv.Quote(dir)
			} else {
				where += " or " + strconv.Quote(dir)
			}
		}
		err := fmt.Errorf("bubble: error: unknown preset %q: no preset file of that name in %s, and no built-in (built-ins: %s)", name, where, strings.Join(BuiltinNames(), ", "))
		if _, statErr := os.Stat(filepath.Join(cwd, name)); statErr == nil {
			return Preset{}, fmt.Errorf("%w; a file named %q exists here — select a preset file by path, e.g. --preset ./%s", err, name, name)
		}
		return Preset{}, err
	}
	return LoadBuiltin(name)
}
