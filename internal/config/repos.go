package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const reposFileName = "repos.json"

const maxRepoNameParts = 3

var repoNamePart = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

type Repo struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	Writable bool   `json:"writable,omitempty"`
}

type RepoAdd struct {
	Repo
	SetMode bool
}

func (r Repo) Mode() string {
	if r.Writable {
		return "writable"
	}
	return "read-only"
}

func PatchFileName(name string) string {
	return strings.ReplaceAll(name, "/", "+") + ".patch"
}

type Repos struct {
	Main  string `json:"main"`
	Added []Repo `json:"added"`
}

func (c Config) ReposFilePath() string {
	return filepath.Join(c.SandboxDir, reposFileName)
}

func ValidRepoName(name string) error {
	parts := strings.Split(name, "/")
	if len(parts) > maxRepoNameParts {
		return fmt.Errorf("repo name %q has more than %d parts", name, maxRepoNameParts)
	}
	for _, part := range parts {
		if !repoNamePart.MatchString(part) || part == "." || part == ".." {
			return fmt.Errorf("repo name %q is not allowed: each part separated by / must start with a letter or digit and use only letters, digits, '.', '_' and '-'", name)
		}
	}
	return nil
}

func RepoNamesClash(a, b string) bool {
	a, b = strings.ToLower(a), strings.ToLower(b)
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

func ReadRepos(c Config) (Repos, bool, error) {
	data, err := os.ReadFile(c.ReposFilePath())
	if os.IsNotExist(err) {
		return Repos{}, false, nil
	}
	if err != nil {
		return Repos{}, false, fmt.Errorf("bubble: error: could not read the repo list %s: %w", c.ReposFilePath(), err)
	}
	var r Repos
	if err := json.Unmarshal(data, &r); err != nil {
		return Repos{}, false, fmt.Errorf("bubble: error: could not parse the repo list %s: %w", c.ReposFilePath(), err)
	}
	if err := r.Validate(); err != nil {
		return Repos{}, false, fmt.Errorf("bubble: error: the repo list %s is not valid: %w", c.ReposFilePath(), err)
	}
	return r, true, nil
}

func (r Repos) Validate() error {
	if err := ValidRepoName(r.Main); err != nil {
		return err
	}
	seen := []string{r.Main}
	for _, repo := range r.Added {
		if err := ValidRepoName(repo.Name); err != nil {
			return err
		}
		if !filepath.IsAbs(repo.Path) {
			return fmt.Errorf("repo %q has a path that is not absolute: %q", repo.Name, repo.Path)
		}
		for _, other := range seen {
			if RepoNamesClash(repo.Name, other) {
				return fmt.Errorf("repo names %q and %q clash", repo.Name, other)
			}
		}
		seen = append(seen, repo.Name)
	}
	return nil
}

func WriteRepos(c Config, r Repos) error {
	if err := r.Validate(); err != nil {
		return fmt.Errorf("bubble: error: refusing to store an invalid repo list: %w", err)
	}
	if err := os.MkdirAll(c.SandboxDir, 0o755); err != nil {
		return fmt.Errorf("bubble: error: could not create sandbox dir for the repo list: %w", err)
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return fmt.Errorf("bubble: error: could not encode the repo list: %w", err)
	}
	tmp, err := os.CreateTemp(c.SandboxDir, reposFileName+".*")
	if err != nil {
		return fmt.Errorf("bubble: error: could not write the repo list: %w", err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return fmt.Errorf("bubble: error: could not write the repo list: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("bubble: error: could not write the repo list: %w", err)
	}
	if err := os.Rename(tmp.Name(), c.ReposFilePath()); err != nil {
		return fmt.Errorf("bubble: error: could not write the repo list: %w", err)
	}
	return nil
}
