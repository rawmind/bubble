package workspace

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"gopkg.in/yaml.v3"

	"bubble/internal/config"
	"bubble/internal/naming"
	"bubble/internal/preset"
	"bubble/internal/readout"
)

const maxFileSize = 1 << 20

const fileExt = ".yaml"

var goTypeRe = regexp.MustCompile(`( in type| into) (\[\])?workspace\.\w+`)

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

type Repo struct {
	Path     string `yaml:"path"`
	Name     string `yaml:"name"`
	Writable bool   `yaml:"writable"`
}

type Workspace struct {
	Main       string   `yaml:"main"`
	As         string   `yaml:"as"`
	Shared     bool     `yaml:"shared"`
	Dockerfile string   `yaml:"dockerfile"`
	Presets    []string `yaml:"presets"`
	Repos      []Repo   `yaml:"repos"`

	AllowNode yaml.Node `yaml:"allow"`

	LimitSites bool     `yaml:"-"`
	Allow      []string `yaml:"-"`

	Name string `yaml:"-"`
	File string `yaml:"-"`
}

func (w Workspace) WithArgs() []string {
	args := make([]string, 0, len(w.Repos))
	for _, r := range w.Repos {
		arg := r.Path
		if r.Name != "" {
			arg += "=" + r.Name
		}
		if r.Writable {
			arg += ":rw"
		} else {
			arg += ":ro"
		}
		args = append(args, arg)
	}
	return args
}

func Dir() (string, error) {
	base, err := config.BaseDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "workspaces"), nil
}

func Names() ([]string, error) {
	dir, err := Dir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("bubble: error: could not list workspaces: %w", err)
	}
	var names []string
	for _, e := range entries {
		name, isYAML := strings.CutSuffix(strings.ToLower(e.Name()), fileExt)
		if isYAML && nameRe.MatchString(name) {
			names = append(names, name)
		}
	}
	return names, nil
}

func Load(name string) (Workspace, error) {
	w, err := read(name)
	if err != nil {
		return Workspace{}, err
	}
	if err := w.checkMain(); err != nil {
		return Workspace{}, w.invalid(err)
	}
	others, err := findByMain(w.Main)
	if err != nil {
		return Workspace{}, err
	}
	for _, other := range others {
		if other.Name != name {
			return Workspace{}, w.invalid(fmt.Errorf("main: %q is the same folder as the main of workspace %s (%q); give one of them another main folder", w.Main, other.Name, other.Main))
		}
	}
	return w, nil
}

func MainFolder(name string) (string, error) {
	w, err := read(name)
	return w.Main, err
}

func FindByMain(dir string) ([]string, error) {
	found, err := findByMain(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, w := range found {
		names = append(names, w.Name)
	}
	return names, nil
}

func findByMain(dir string) ([]Workspace, error) {
	names, err := Names()
	if err != nil {
		return nil, err
	}
	var found []Workspace
	for _, name := range names {
		w, err := read(name)
		if err == nil && sameFolder(w.Main, dir) {
			found = append(found, w)
		}
	}
	return found, nil
}

func NamesBySandbox() map[string]string {
	names, err := Names()
	if err != nil {
		return nil
	}
	bySandbox := map[string]string{}
	for _, name := range names {
		w, err := read(name)
		if err != nil {
			continue
		}
		sandbox, err := naming.NameWithPostfix(w.Main)
		if err != nil {
			continue
		}
		if first, taken := bySandbox[sandbox]; taken {
			name = first + ", " + name
		}
		bySandbox[sandbox] = name
	}
	return bySandbox
}

func read(name string) (Workspace, error) {
	file, err := filePath(name)
	if err != nil {
		return Workspace{}, err
	}
	data, err := readFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return Workspace{}, missing(name, file)
	}
	if err != nil {
		return Workspace{}, fmt.Errorf("bubble: error: cannot read workspace %s (%q): %w", name, file, err)
	}
	return parse(name, file, data)
}

func missing(name, file string) error {
	return fmt.Errorf("bubble: error: there is no workspace %s (%q); bubble workspaces ls lists those you have, and bubble workspaces create saves a new one", name, file)
}

func ExistingFile(name string) (string, error) {
	file, err := filePath(name)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(file); errors.Is(err, os.ErrNotExist) {
		return "", missing(name, file)
	} else if err != nil {
		return "", fmt.Errorf("bubble: error: cannot read workspace %s (%q): %w", name, file, err)
	}
	return file, nil
}

func filePath(name string) (string, error) {
	if !nameRe.MatchString(name) {
		return "", fmt.Errorf("bubble: error: workspace name %q is not allowed: use up to 32 lowercase letters, digits and '-', starting with a letter or digit", name)
	}
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, name+fileExt), nil
}

func parse(name, file string, data []byte) (Workspace, error) {
	w := Workspace{Name: name, File: file}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&w); err != nil && !errors.Is(err, io.EOF) {
		return Workspace{}, w.invalid(plainYAMLError(err))
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return Workspace{}, w.invalid(errors.New("it has more after the first YAML document; remove the --- line and put everything in one document"))
	}
	if err := w.normalize(); err != nil {
		return Workspace{}, w.invalid(err)
	}
	return w, nil
}

func plainYAMLError(err error) error {
	message := strings.TrimPrefix(err.Error(), "yaml: ")
	var typeErr *yaml.TypeError
	if errors.As(err, &typeErr) {
		message = strings.Join(typeErr.Errors, "; ")
	}
	return errors.New(readout.Inline(goTypeRe.ReplaceAllString(message, "")))
}

func readFile(file string) ([]byte, error) {
	f, err := os.OpenFile(file, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("it is not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxFileSize {
		return nil, fmt.Errorf("it is larger than %d bytes", maxFileSize)
	}
	return data, nil
}

func (w Workspace) invalid(err error) error {
	return fmt.Errorf("bubble: error: workspace %s (%q) is not valid: %w", w.Name, w.File, err)
}

func (w *Workspace) normalize() error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("could not resolve home directory: %w", err)
	}
	if w.Main == "" {
		return errors.New("main: is missing; give the full path of the main repo")
	}
	if w.Main, err = fullPath(home, w.Main); err != nil {
		return fmt.Errorf("main: %w", err)
	}
	if w.As != "" {
		if err := config.ValidRepoName(w.As); err != nil {
			return fmt.Errorf("as: %w", err)
		}
	}
	if w.Dockerfile != "" {
		if w.Dockerfile, err = fullPath(home, w.Dockerfile); err != nil {
			return fmt.Errorf("dockerfile: %w", err)
		}
	}
	for i := range w.Repos {
		r := &w.Repos[i]
		if r.Path, err = fullPath(home, r.Path); err != nil {
			return fmt.Errorf("repos[%d] path: %w", i, err)
		}
		if strings.ContainsAny(r.Path, ":=") {
			return fmt.Errorf("repos[%d] path: %q contains ':' or '=', which bubble does not support in a repo path", i, r.Path)
		}
		if r.Name != "" {
			if err := config.ValidRepoName(r.Name); err != nil {
				return fmt.Errorf("repos[%d] name: %w", i, err)
			}
		}
	}
	if err := w.readAllow(); err != nil {
		return fmt.Errorf("allow: %w", err)
	}
	for i, p := range w.Presets {
		if preset.IsSearchForm(p) {
			continue
		}
		if w.Presets[i], err = fullPath(home, p); err != nil {
			return fmt.Errorf("presets[%d]: %w", i, err)
		}
	}
	return nil
}

func (w Workspace) checkMain() error {
	info, err := os.Stat(w.Main)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("main: %q does not exist", w.Main)
	}
	if err != nil {
		return fmt.Errorf("main: cannot read %q: %w", w.Main, errors.Unwrap(err))
	}
	if !info.IsDir() {
		return fmt.Errorf("main: %q is not a folder", w.Main)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("could not resolve home directory: %w", err)
	}
	if within(home, w.Main) {
		return fmt.Errorf("main: %q is your home folder or a folder around it, not a project", w.Main)
	}
	if err := CheckOutsideSettings(w.Main); err != nil {
		return fmt.Errorf("main: %w", err)
	}
	return nil
}

func CheckOutsideSettings(folder string) error {
	base, err := config.BaseDir()
	if err != nil {
		return err
	}
	for _, settings := range []string{base, filepath.Join(base, "workspaces"), filepath.Join(base, "presets"), filepath.Join(base, "sandboxes")} {
		if within(settings, folder) || within(folder, settings) {
			return fmt.Errorf("%q holds bubble's own settings, or is inside them (%q); the sandbox could read them, and an exported patch could change your workspaces and presets", folder, settings)
		}
	}
	return nil
}

func resolveExisting(folder string) string {
	if resolved, err := filepath.EvalSymlinks(folder); err == nil {
		return resolved
	}
	parent := filepath.Dir(folder)
	if parent == folder {
		return folder
	}
	return filepath.Join(resolveExisting(parent), filepath.Base(folder))
}

func within(inner, outer string) bool {
	for dir := resolveExisting(inner); ; dir = filepath.Dir(dir) {
		if sameFolder(dir, outer) {
			return true
		}
		if dir == filepath.Dir(dir) {
			return false
		}
	}
}

func fullPath(home, p string) (string, error) {
	if p == "~" || strings.HasPrefix(p, "~/") {
		p = home + p[1:]
	}
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("%q is not a full path; start it with / or ~/", p)
	}
	return filepath.Clean(p), nil
}

func sameFolder(a, b string) bool {
	if a == b {
		return true
	}
	ai, aerr := os.Stat(a)
	bi, berr := os.Stat(b)
	return aerr == nil && berr == nil && os.SameFile(ai, bi)
}
