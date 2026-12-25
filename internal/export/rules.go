package export

import (
	"maps"
	"slices"
	"strings"

	"bubble/internal/hostexport"
)

const maxRuleRounds = 16

func (r *builtExport) pullWithRules(files, rules []hostexport.Entry, changes map[string]*hostexport.TreeEntry, source *hostexport.IgnoreSource, budget *pullBudget) (map[string]pulledFile, map[string]string, error) {
	pulled, ids := map[string]pulledFile{}, map[string]string{}
	pull := func(names []string) error {
		p, i, err := r.pull(names, budget)
		maps.Copy(pulled, p)
		maps.Copy(ids, i)
		return err
	}
	pending := entryNames(files)
	if slices.ContainsFunc(pending, hostexport.IsGitignore) {
		if err := pull(pending); err != nil {
			return nil, nil, err
		}
		pending = nil
	}

	source.Gitignores = map[string]string{}
	sizes := map[string]int64{}
	for name, e := range r.t0 {
		if _, deleted := changes[name]; deleted || !hostexport.IsGitignore(name) {
			continue
		}
		mode, id, size := e.Mode, e.ID, r.t0Sizes[name]
		if p, ok := pulled[name]; ok {
			mode, id, size = p.mode, ids[name], p.size
		}
		if mode != hostexport.ModeLink {
			source.Gitignores[name], sizes[name] = id, size
		}
	}
	if err := refuseHugeRules(sizes); err != nil {
		return nil, nil, err
	}

	waiting := entryNames(rules)
	for round := 1; len(waiting) > 0; round++ {
		next := waiting
		waiting = nil
		if round <= maxRuleRounds {
			var err error
			if next, waiting, err = r.rulesToRead(next, *source); err != nil {
				return nil, nil, err
			}
		}
		if err := pull(append(pending, next...)); err != nil {
			return nil, nil, err
		}
		pending = nil
		for _, name := range next {
			source.Gitignores[name], sizes[name] = ids[name], pulled[name].size
		}
		if err := refuseHugeRules(sizes); err != nil {
			return nil, nil, err
		}
	}
	if err := pull(pending); err != nil {
		return nil, nil, err
	}
	return pulled, ids, nil
}

func (r *builtExport) rulesToRead(names []string, source hostexport.IgnoreSource) (next, later []string, err error) {
	next, later = topmostRules(names)
	var dirs []string
	for _, name := range next {
		if dir := folderOf(name); dir != "" {
			dirs = append(dirs, dir)
		}
	}
	ignored, err := hostexport.IgnoredFolders(r.ws, source, dirs)
	if err != nil {
		return nil, nil, err
	}
	inIgnored := func(name string) bool { return underIgnored(name, ignored) }
	return slices.DeleteFunc(next, inIgnored), slices.DeleteFunc(later, inIgnored), nil
}

func underIgnored(name string, ignored map[string]bool) bool {
	for dir := folderOf(name); dir != ""; dir = folderOf(dir) {
		if ignored[dir] {
			return true
		}
	}
	return false
}

func (r *builtExport) checkLockedFolders(dirs []string, source hostexport.IgnoreSource) (int, error) {
	ignored, err := hostexport.IgnoredFolders(r.ws, source, dirs)
	if err != nil {
		return 0, err
	}
	var needed []string
	for _, dir := range dirs {
		if !ignored[dir] && !underIgnored(dir, ignored) {
			needed = append(needed, dir)
		}
	}
	return len(dirs) - len(needed), refuseLockedFolders(needed)
}

func refuseLockedFolders(dirs []string) error {
	if len(dirs) == 0 {
		return nil
	}
	return listingFail("the sandbox user cannot open these folders, so bubble cannot tell what is in them, and nothing was written: %s. In the sandbox, make them readable (`chmod u+rx <folder>`), then export again; new folders you do not need can also be deleted or added to .gitignore. If root owns files of this project, starting `bubble shell` gives them back to the sandbox user; it does not do that for repos added to the project", quoteNames(dirs))
}

func topmostRules(names []string) (top, below []string) {
	holders := map[string]bool{}
	for _, name := range names {
		holders[folderOf(name)] = true
	}
	for _, name := range names {
		covered := false
		for dir := folderOf(name); dir != "" && !covered; {
			dir = folderOf(dir)
			covered = holders[dir]
		}
		if covered {
			below = append(below, name)
		} else {
			top = append(top, name)
		}
	}
	return top, below
}

func folderOf(name string) string {
	return name[:max(strings.LastIndexByte(name, '/'), 0)]
}

func entryNames(entries []hostexport.Entry) []string {
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name
	}
	return names
}
