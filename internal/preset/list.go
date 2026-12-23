package preset

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
)

const (
	FromProject = "current folder"
	FromUser    = "user"
	FromBuiltin = "built-in"
)

const (
	StatusUsed    = "used"
	StatusHidden  = "hidden"
	StatusRefused = "refused"
	StatusBlocked = "blocked"
	StatusInvalid = "invalid"
)

type Listing struct {
	Name    string
	From    string
	Path    string
	Status  string
	Problem string
}

func presetNamesIn(dir string, presetsOnly bool) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		base, isPreset := presetBaseName(e.Name())
		if !isPreset || base == "" || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if presetsOnly && !decodesAsPreset(filepath.Join(dir, e.Name())) {
			continue
		}
		names = append(names, strings.ToLower(base))
	}
	return names
}

func decodesAsPreset(path string) bool {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxPresetSize+1))
	if err != nil || len(data) > MaxPresetSize {
		return false
	}
	p, err := Decode(data, path)
	return err == nil && p.Name != ""
}

func List(cwd string) []Listing {
	user := UserPresetDir()
	cwdIsUser := user != "" && isUserPresetDir(cwd, user)
	seen := map[string]struct{}{}
	var names []string
	add := func(list []string) {
		for _, n := range list {
			if _, ok := seen[n]; !ok {
				seen[n] = struct{}{}
				names = append(names, n)
			}
		}
	}
	add(BuiltinNames())
	if user != "" {
		add(presetNamesIn(user, false))
	}
	if !cwdIsUser {
		add(presetNamesIn(cwd, true))
	}
	sort.Strings(names)

	cache := dirNames{}
	var out []Listing
	for _, name := range names {
		out = append(out, listName(cwd, user, cwdIsUser, name, cache)...)
	}
	return out
}

func listName(cwd, user string, cwdIsUser bool, name string, cache dirNames) []Listing {
	var rows []Listing
	look := func(dir, from string) {
		path, err := findInDirCached(dir, name, cache)
		switch {
		case err != nil:
			rows = append(rows, Listing{Name: name, From: from, Status: StatusInvalid, Problem: err.Error()})
		case path != "":
			row := Listing{Name: name, From: from, Path: path}
			if p, err := loadPresetFile(path, path); err != nil {
				row.Status, row.Problem = StatusInvalid, err.Error()
			} else if p.Name != name {
				row.Status, row.Problem = StatusInvalid, "declares name "+p.Name+", not "+name
			}
			rows = append(rows, row)
		}
	}
	if !cwdIsUser {
		look(cwd, FromProject)
	}
	if user != "" {
		look(user, FromUser)
	}
	if slices.Contains(BuiltinNames(), name) {
		rows = append(rows, Listing{Name: name, From: FromBuiltin})
	}
	if len(rows) == 0 {
		return nil
	}
	rest := StatusHidden
	switch {
	case rows[0].From == FromProject && rows[0].Path != "" && len(rows) > 1:
		rows[0].Status = StatusRefused
		rows[0].Problem = "a file in the current folder may not replace a built-in or your preset; select it by path"
		rest = StatusBlocked
	case rows[0].Status == StatusInvalid:
		rest = StatusBlocked
	default:
		rows[0].Status = StatusUsed
	}
	for i := 1; i < len(rows); i++ {
		if rows[i].Status == "" {
			rows[i].Status = rest
		}
	}
	return rows
}

func CompletionNames(cwd string) []string {
	var names []string
	for _, l := range List(cwd) {
		if l.Status == StatusUsed && l.From != FromProject {
			names = append(names, l.Name)
		}
	}
	return names
}
