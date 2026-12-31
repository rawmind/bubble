package workspace

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

type fileRepo struct {
	Path     string `yaml:"path"`
	Name     string `yaml:"name,omitempty"`
	Writable bool   `yaml:"writable,omitempty"`
}

type fileContent struct {
	Main       string     `yaml:"main"`
	Presets    []string   `yaml:"presets,omitempty"`
	Repos      []fileRepo `yaml:"repos,omitempty"`
	Dockerfile string     `yaml:"dockerfile,omitempty"`
	Allow      []string   `yaml:"allow,omitempty"`
	As         string     `yaml:"as,omitempty"`
	Shared     bool       `yaml:"shared,omitempty"`
}

func CheckNew(name, main string) error {
	file, err := filePath(name)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(file); err == nil {
		return alreadyExists(name, file)
	} else if !errors.Is(err, os.ErrNotExist) {
		return couldNotWrite(name, file, err)
	}
	if err := (Workspace{Main: main}).checkMain(); err != nil {
		return fmt.Errorf("bubble: error: %w", err)
	}
	others, err := findByMain(main)
	if err != nil {
		return err
	}
	if len(others) > 0 {
		return fmt.Errorf("bubble: error: %q is already the main folder of workspace %s (%q); use that one, or give another folder with --main", main, others[0].Name, others[0].File)
	}
	return nil
}

func Create(w Workspace) (file string, content []byte, err error) {
	if err := CheckNew(w.Name, w.Main); err != nil {
		return "", nil, err
	}
	if file, err = filePath(w.Name); err != nil {
		return "", nil, err
	}
	if content, err = w.encode(); err != nil {
		return "", nil, couldNotWrite(w.Name, file, err)
	}
	stored, err := parse(w.Name, file, content)
	if err != nil {
		return "", nil, err
	}
	if !stored.sameSetup(w) {
		return "", nil, couldNotWrite(w.Name, file, errors.New("a path or name contains characters that do not survive in the file"))
	}
	if err := writeNew(file, content); errors.Is(err, os.ErrExist) {
		return "", nil, alreadyExists(w.Name, file)
	} else if err != nil {
		return "", nil, couldNotWrite(w.Name, file, err)
	}
	return file, content, nil
}

func (w Workspace) encode() ([]byte, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	content := fileContent{Main: shortPath(home, w.Main), Allow: w.Allow, As: w.As, Shared: w.Shared}
	for _, p := range w.Presets {
		content.Presets = append(content.Presets, shortPath(home, p))
	}
	for _, r := range w.Repos {
		content.Repos = append(content.Repos, fileRepo{Path: shortPath(home, r.Path), Name: r.Name, Writable: r.Writable})
	}
	if w.Dockerfile != "" {
		content.Dockerfile = shortPath(home, w.Dockerfile)
	}
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(content); err != nil {
		return nil, err
	}
	return out.Bytes(), enc.Close()
}

func (w Workspace) sameSetup(o Workspace) bool {
	return w.Main == o.Main && w.As == o.As && w.Shared == o.Shared && w.Dockerfile == o.Dockerfile &&
		slices.Equal(w.Presets, o.Presets) && slices.Equal(w.Repos, o.Repos) && slices.Equal(w.Allow, o.Allow)
}

func shortPath(home, p string) string {
	if rest, below := strings.CutPrefix(p, filepath.Clean(home)+"/"); below {
		return "~/" + rest
	}
	return p
}

func writeNew(file string, content []byte) error {
	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".new-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(content); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Link(tmp.Name(), file)
}

func alreadyExists(name, file string) error {
	return fmt.Errorf("bubble: error: workspace %s already exists (%q); edit that file, or remove it and run this again", name, file)
}

func couldNotWrite(name, file string, err error) error {
	return fmt.Errorf("bubble: error: could not write workspace %s (%q): %w", name, file, err)
}
