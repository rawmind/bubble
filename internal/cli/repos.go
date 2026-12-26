package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"bubble/internal/config"
	"bubble/internal/workspace"
)

var withFlag []string
var asFlag string

type withSpec struct {
	raw      string
	path     string
	name     string
	setMode  bool
	writable bool
}

func parseWithFlag(raw string) (withSpec, error) {
	spec := withSpec{raw: raw}
	value := raw
	switch {
	case strings.HasSuffix(value, ":rw"):
		value, spec.setMode, spec.writable = strings.TrimSuffix(value, ":rw"), true, true
	case strings.HasSuffix(value, ":ro"):
		value, spec.setMode = strings.TrimSuffix(value, ":ro"), true
	}
	if strings.Contains(value, ":") {
		return spec, fmt.Errorf("bubble: error: --with %s: a repo path cannot contain ':'; the only suffixes are :rw (writable) and :ro (read-only)", raw)
	}
	if strings.Count(value, "=") > 1 {
		return spec, fmt.Errorf("bubble: error: --with %s: a repo path cannot contain '='; use --with <path>=<name>", raw)
	}
	if i := strings.Index(value, "="); i >= 0 {
		spec.path, spec.name = value[:i], value[i+1:]
		if spec.name == "" {
			return spec, fmt.Errorf("bubble: error: --with %s: the name after '=' is empty", raw)
		}
	} else {
		spec.path = value
	}
	if spec.path == "" {
		return spec, fmt.Errorf("bubble: error: --with %s: no path given", raw)
	}
	return spec, nil
}

func resolveRepoPath(raw, cwd, home string) (string, error) {
	p := raw
	if p == "~" || strings.HasPrefix(p, "~/") {
		p = home + p[1:]
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(cwd, p)
	}
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%s does not exist", p)
		}
		return "", fmt.Errorf("cannot resolve %s: %w", p, err)
	}
	return resolved, nil
}

const maxRepoPathLen = 1024

func checkRepoRoot(path, home string) error {
	if samePath(path, "/") || samePath(path, home) || samePath(path, resolvedHome(home)) {
		return fmt.Errorf("%s is the root or home folder, not a repo", path)
	}
	if strings.ContainsAny(path, ":=") {
		return fmt.Errorf("%s contains ':' or '=', which bubble cannot pass to its copy step safely", path)
	}
	if len(path) > maxRepoPathLen || path != strings.TrimSpace(path) || strings.ContainsFunc(path, unicode.IsControl) {
		return fmt.Errorf("%q is longer than %d bytes, ends in a space or contains a control character, which bubble does not support in a repo path", path, maxRepoPathLen)
	}
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%s does not exist", path)
		}
		return fmt.Errorf("cannot read %s: %w", path, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a folder", path)
	}
	if err := workspace.CheckOutsideSettings(path); err != nil {
		return err
	}
	gitInfo, err := os.Lstat(filepath.Join(path, ".git"))
	if err != nil {
		return fmt.Errorf("%s is not the top folder of a git repo (it has no .git folder)", path)
	}
	if gitInfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s has a .git that is a link to another folder, which is not copied into the sandbox; add the folder that holds the real .git instead", path)
	}
	if !gitInfo.IsDir() {
		return fmt.Errorf("%s is a git worktree or submodule (its .git is a file that points elsewhere), which does not work once copied into the sandbox; add the main checkout of that repo instead", path)
	}
	return nil
}

func resolvedHome(home string) string {
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		return resolved
	}
	return home
}

func samePath(a, b string) bool {
	if a == b {
		return true
	}
	ai, aerr := os.Stat(a)
	bi, berr := os.Stat(b)
	return aerr == nil && berr == nil && os.SameFile(ai, bi)
}

func pathsOverlap(a, b string) bool {
	return pathWithin(a, b) || pathWithin(b, a)
}

func pathWithin(inner, outer string) bool {
	for p := inner; ; p = filepath.Dir(p) {
		if samePath(p, outer) {
			return true
		}
		if p == filepath.Dir(p) {
			return false
		}
	}
}

func defaultRepoName(path, flagHint string) (string, error) {
	name := filepath.Base(path)
	if err := config.ValidRepoName(name); err != nil {
		return "", fmt.Errorf("the folder name %q cannot be used as a repo name in the sandbox; give one with %s", name, flagHint)
	}
	return name, nil
}

func resolveRepos(cwd, home string, stored config.Repos, withs []string, as string) (config.Repos, error) {
	repos, _, err := resolveReposRequested(cwd, cwd, home, stored, withs, as)
	return repos, err
}

func resolveReposRequested(cwd, callerDir, home string, stored config.Repos, withs []string, as string) (config.Repos, []config.RepoAdd, error) {
	projectDir, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		projectDir = cwd
	}

	result := config.Repos{Main: stored.Main}
	if as != "" {
		if err := config.ValidRepoName(as); err != nil {
			return config.Repos{}, nil, fmt.Errorf("bubble: error: --as %s: %w", as, err)
		}
		result.Main = as
	}
	if result.Main == "" {
		name, err := defaultRepoName(projectDir, "--as <name>")
		if err != nil {
			return config.Repos{}, nil, fmt.Errorf("bubble: error: %w", err)
		}
		result.Main = name
	}

	for _, repo := range stored.Added {
		if err := checkRepoRoot(repo.Path, home); err != nil {
			return config.Repos{}, nil, fmt.Errorf("bubble: error: repo %s can no longer be copied in: %v. If it moved, add it again with `--with <new path>=%s` after `bubble repo rm %s`; if you no longer need it, run `bubble repo rm %s`", repo.Name, err, repo.Name, repo.Name, repo.Name)
		}
		if config.RepoNamesClash(repo.Name, result.Main) {
			return config.Repos{}, nil, fmt.Errorf("bubble: error: the name %q for this project clashes with the added repo %s; pick another with --as <name>", result.Main, repo.Name)
		}
		result.Added = append(result.Added, repo)
	}

	var seenThisRun []string
	var requested []config.RepoAdd
	for _, raw := range withs {
		spec, err := parseWithFlag(raw)
		if err != nil {
			return config.Repos{}, nil, err
		}
		path, err := resolveRepoPath(spec.path, callerDir, home)
		if err != nil {
			return config.Repos{}, nil, fmt.Errorf("bubble: error: --with %s: %v", raw, err)
		}
		if err := checkRepoRoot(path, home); err != nil {
			return config.Repos{}, nil, fmt.Errorf("bubble: error: --with %s: %v", raw, err)
		}
		if slices.ContainsFunc(seenThisRun, func(seen string) bool { return samePath(seen, path) }) {
			return config.Repos{}, nil, fmt.Errorf("bubble: error: --with %s: %s is given more than once", raw, path)
		}
		seenThisRun = append(seenThisRun, path)
		name := spec.name
		if name == "" {
			if name, err = defaultRepoName(path, "--with "+spec.path+"=<name>"); err != nil {
				return config.Repos{}, nil, fmt.Errorf("bubble: error: --with %s: %v", raw, err)
			}
		} else if err := config.ValidRepoName(name); err != nil {
			return config.Repos{}, nil, fmt.Errorf("bubble: error: --with %s: %v", raw, err)
		}

		if i, ok := findRepoIndexByPath(result.Added, path); ok {
			existing := result.Added[i]
			if spec.name != "" && existing.Name != name {
				return config.Repos{}, nil, fmt.Errorf("bubble: error: --with %s: %s is already in this workspace as %s; to rename it, run `bubble repo rm %s` and add it again", raw, path, existing.Name, existing.Name)
			}
			if spec.setMode {
				existing.Writable = spec.writable
				result.Added[i] = existing
			}
			requested = append(requested, config.RepoAdd{Repo: existing, SetMode: spec.setMode})
			continue
		}
		if pathsOverlap(path, projectDir) {
			return config.Repos{}, nil, fmt.Errorf("bubble: error: --with %s: %s is this project, or inside or around it", raw, path)
		}
		for _, other := range result.Added {
			if pathsOverlap(path, other.Path) {
				return config.Repos{}, nil, fmt.Errorf("bubble: error: --with %s: %s is inside or around the repo %s (%s)", raw, path, other.Name, other.Path)
			}
		}
		if config.RepoNamesClash(name, result.Main) {
			return config.Repos{}, nil, fmt.Errorf("bubble: error: --with %s: the name %q clashes with this project's name %q; give another with --with %s=<name>", raw, name, result.Main, spec.path)
		}
		for _, other := range result.Added {
			if config.RepoNamesClash(name, other.Name) {
				return config.Repos{}, nil, fmt.Errorf("bubble: error: --with %s: the name %q clashes with the repo %s; give another with --with %s=<name>", raw, name, other.Name, spec.path)
			}
		}
		repo := config.Repo{Name: name, Path: path, Writable: spec.writable}
		result.Added = append(result.Added, repo)
		requested = append(requested, config.RepoAdd{Repo: repo, SetMode: true})
	}

	if err := result.Validate(); err != nil {
		return config.Repos{}, nil, fmt.Errorf("bubble: error: %w", err)
	}
	return result, requested, nil
}

func findRepoIndexByPath(repos []config.Repo, path string) (int, bool) {
	for i, repo := range repos {
		if samePath(repo.Path, path) {
			return i, true
		}
	}
	return -1, false
}

func loadRepos(cfg *config.Config, cwd, callerDir string, withs []string, as string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("bubble: error: could not resolve home directory: %w", err)
	}
	stored, _, err := config.ReadRepos(*cfg)
	if err != nil {
		return err
	}
	repos, requested, err := resolveReposRequested(cwd, callerDir, home, stored, withs, as)
	if err != nil {
		return err
	}
	cfg.MainRepo = repos.Main
	cfg.AddedRepos = repos.Added
	cfg.RepoAs = as
	cfg.RepoAdds = requested
	return nil
}
