package preset

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const MaxCopySize = 1 << 20

type Copy struct {
	From string `yaml:"from"`
	To   string `yaml:"to"`
}

type HostFile struct {
	Preset string
	From   string
	To     string
	Data   []byte
}

func (p *Preset) allowCopyFrom(resolved string) error {
	if len(p.Copy) == 0 {
		return nil
	}
	user := UserPresetDir()
	if user == "" || !isUserPresetDir(filepath.Dir(resolved), user) {
		return fmt.Errorf("bubble: error: preset %q uses copy:, which reads files from your Mac. Only built-in presets and those in %q may do that, since a cloned repo could ship one that takes your keys; move the preset there if you trust it", resolved, user)
	}
	p.mayCopy = true
	return nil
}

func copyOffenders(p Preset) []string {
	var out []string
	mounts := map[string]string{}
	for _, m := range p.Mounts {
		mounts[path.Clean(m.Path)] = m.Kind
	}
	seen := map[string]bool{}
	for i, c := range p.Copy {
		where := fmt.Sprintf("copy[%d]", i)
		switch {
		case c.From == "":
			out = append(out, where+" from: is missing")
		case strings.ContainsAny(c.From, "\x00\n\r"):
			out = append(out, fmt.Sprintf("%s from: %q contains a control character", where, c.From))
		case !strings.HasPrefix(c.From, "~/") && !strings.HasPrefix(c.From, "/"):
			out = append(out, fmt.Sprintf("%s from: %q must start with ~/ or /", where, c.From))
		}
		if bad := pathOffenders(where+" to", c.To); len(bad) > 0 {
			out = append(out, bad...)
			continue
		}
		to := path.Clean(c.To)
		if mounts[path.Dir(to)] != "dir" {
			out = append(out, fmt.Sprintf("%s to: %q must be directly inside a folder this preset declares under mounts: with kind: dir", where, c.To))
		}
		if _, taken := mounts[to]; taken || seen[to] {
			out = append(out, fmt.Sprintf("%s to: %q is already declared by this preset", where, c.To))
		}
		seen[to] = true
	}
	return out
}

func HostFiles(presets []Preset) ([]HostFile, error) {
	var files []HostFile
	var problems []string
	for _, p := range presets {
		if len(p.Copy) == 0 {
			continue
		}
		if !p.mayCopy {
			return nil, fmt.Errorf("bubble: internal error: preset %q may not copy files from the host", p.SourceRef())
		}
		for _, c := range p.Copy {
			data, err := readHostFile(c.From)
			if err != nil {
				problems = append(problems, fmt.Sprintf("  • %s: %v", strconv.Quote(c.From), err))
				continue
			}
			files = append(files, HostFile{Preset: p.Name, From: c.From, To: path.Clean(c.To), Data: data})
		}
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("bubble: error: a preset copies files from your Mac that bubble cannot read, so the sandbox was not started:\n%s\n→ create them, or start without the preset", strings.Join(problems, "\n"))
	}
	return files, nil
}

func readHostFile(from string) ([]byte, error) {
	name := from
	if rest, ok := strings.CutPrefix(from, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, errors.New("your home folder is not known")
		}
		name = filepath.Join(home, rest)
	}
	f, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, errors.New("the file does not exist")
	case errors.Is(err, fs.ErrPermission):
		return nil, errors.New("you may not read this file")
	case err != nil:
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
	data, err := io.ReadAll(io.LimitReader(f, MaxCopySize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxCopySize {
		return nil, fmt.Errorf("it is larger than %d MiB", MaxCopySize>>20)
	}
	return data, nil
}
