package copyrecord

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/text/unicode/norm"

	"bubble/internal/readout"
)

var runHostRepoGit = func(dir string, args ...string) ([]byte, error) {
	return runHostRepoGitInput(dir, nil, args...)
}

var hostRepoGitConfig = []string{
	"-c", "core.fsmonitor=false",
	"-c", "core.precomposeUnicode=false",
	"-c", "core.quotePath=true",
	"-c", "safe.bareRepository=explicit",
}

func hostRepoGitEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "GIT_") || strings.HasPrefix(kv, "LC_") || strings.HasPrefix(kv, "LANG") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "LC_ALL=C", "LANGUAGE=C")
}

var runHostRepoGitInput = func(dir string, stdin io.Reader, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	full := append(append([]string{"-C", dir}, hostRepoGitConfig...), args...)
	cmd := boundedCommand(ctx, "git", full...)
	cmd.Env = hostRepoGitEnv()
	cmd.Stdin = stdin
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err = explainTimeout(ctx, commandTimeout, err); err != nil {
		return out, &hostGitError{err: err, stderr: strings.TrimSpace(stderr.String())}
	}
	return out, nil
}

type hostGitError struct {
	err    error
	stderr string
}

func (e *hostGitError) Error() string {
	if d := lastLine(e.stderr); d != "" {
		return e.err.Error() + ": " + d
	}
	return e.err.Error()
}

func (e *hostGitError) Unwrap() error { return e.err }

func notAGitRepo(err error) bool {
	var g *hostGitError
	return errors.As(err, &g) && strings.Contains(g.stderr, "not a git repository")
}

func HostGitEnv() []string { return hostRepoGitEnv() }

type hostFiles struct {
	git          bool
	prefix       string
	above        map[string][]byte
	objectFormat string
	commit       string
	files        map[string]struct{}
	nfc          map[string]struct{}
	folded       map[string]struct{}
	gitlinks     []string
	excludes     []byte
}

func listHostFiles(dir string) (hostFiles, error) {
	out, err := runHostRepoGit(dir, "rev-parse", "--is-inside-work-tree")
	if err != nil {
		if notAGitRepo(err) {
			return hostFiles{objectFormat: "sha1"}, nil
		}
		return hostFiles{}, fmt.Errorf("bubble: error: could not tell whether %s is in a git repo: %v", readout.Inline(dir), readout.Inline(err.Error()))
	}
	if strings.TrimSpace(string(out)) != "true" {
		return hostFiles{}, fmt.Errorf("bubble: error: %s is inside a git folder, not a work tree; bubble copies only work trees or plain folders", readout.Inline(dir))
	}
	excludes, err := hostGlobalExcludes(dir)
	if err != nil {
		return hostFiles{}, err
	}
	h := hostFiles{git: true, files: map[string]struct{}{}, nfc: map[string]struct{}{}, excludes: excludes}
	if h.prefix, h.above, err = gitignoresAbove(dir); err != nil {
		return hostFiles{}, err
	}
	format, err := runHostRepoGit(dir, "rev-parse", "--show-object-format")
	if err != nil {
		return hostFiles{}, fmt.Errorf("bubble: error: could not read the object format of %s: %v", readout.Inline(dir), err)
	}
	h.objectFormat = strings.TrimSpace(string(format))
	if h.objectFormat != "sha1" && h.objectFormat != "sha256" {
		return hostFiles{}, fmt.Errorf("bubble: error: %s uses the object format %s, which bubble does not know", readout.Inline(dir), readout.Inline(h.objectFormat))
	}
	if head, err := runHostRepoGit(dir, "rev-parse", "--verify", "-q", "HEAD"); err == nil {
		h.commit = strings.TrimSpace(string(head))
	}
	listed, err := runHostRepoGit(dir, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	if err != nil {
		return hostFiles{}, fmt.Errorf("bubble: error: could not list the files of %s with git: %v", readout.Inline(dir), err)
	}
	if ignoreCase, err := runHostRepoGit(dir, "config", "--type=bool", "core.ignorecase"); err == nil && strings.TrimSpace(string(ignoreCase)) == "true" {
		h.folded = map[string]struct{}{}
	}
	for _, name := range strings.Split(string(listed), "\x00") {
		if name == "" {
			continue
		}
		h.files[name] = struct{}{}
		h.nfc[norm.NFC.String(name)] = struct{}{}
		if h.folded != nil {
			h.folded[foldName(name)] = struct{}{}
		}
	}
	staged, err := runHostRepoGit(dir, "ls-files", "-z", "--stage")
	if err != nil {
		return hostFiles{}, fmt.Errorf("bubble: error: could not list the index of %s with git: %v", readout.Inline(dir), err)
	}
	for _, rec := range strings.Split(string(staged), "\x00") {
		meta, name, ok := strings.Cut(rec, "\t")
		if ok && strings.HasPrefix(meta, "160000 ") {
			h.gitlinks = append(h.gitlinks, name)
		}
	}
	return h, nil
}

func gitignoresAbove(dir string) (string, map[string][]byte, error) {
	out, err := runHostRepoGit(dir, "rev-parse", "--show-prefix")
	if err != nil {
		return "", nil, fmt.Errorf("bubble: error: could not find where %s sits in its git repo: %v", readout.Inline(dir), err)
	}
	prefix := strings.TrimSuffix(strings.TrimSuffix(string(out), "\n"), "/")
	if prefix == "" {
		return "", nil, nil
	}
	out, err = runHostRepoGit(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", nil, fmt.Errorf("bubble: error: could not find the top of the git repo around %s: %v", readout.Inline(dir), err)
	}
	top := strings.TrimSuffix(string(out), "\n")
	parts := strings.Split(prefix, "/")
	above := map[string][]byte{}
	for i := range parts {
		rel := strings.Join(parts[:i], "/")
		p := filepath.Join(top, filepath.FromSlash(rel), ".gitignore")
		info, err := os.Lstat(p)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		data, err := readOptionalFile(p)
		if err != nil {
			return "", nil, err
		}
		above[rel] = data
	}
	return prefix, above, nil
}

func (h hostFiles) lists(name string) bool {
	if !h.git {
		return true
	}
	if _, ok := h.files[name]; ok {
		return true
	}
	if _, ok := h.nfc[norm.NFC.String(name)]; ok {
		return true
	}
	_, ok := h.folded[foldName(name)]
	return ok
}

func foldName(name string) string {
	return strings.ToLower(norm.NFC.String(name))
}

func nestedRepos(visible []visibleEntry, gitlinks []string) []string {
	set := map[string]struct{}{}
	for _, e := range visible {
		if e.name == ".git" {
			continue
		}
		if parent, last := splitLast(e.name); last == ".git" {
			set[parent] = struct{}{}
		}
	}
	byNFC := map[string]string{}
	for _, e := range visible {
		if e.kind == 'd' {
			byNFC[norm.NFC.String(e.name)] = e.name
		}
	}
	for _, g := range gitlinks {
		if v, ok := byNFC[norm.NFC.String(g)]; ok {
			set[v] = struct{}{}
		} else {
			set[g] = struct{}{}
		}
	}
	out := make([]string, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func splitLast(name string) (string, string) {
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		return name[:i], name[i+1:]
	}
	return "", name
}

func underAny(name string, dirs []string) bool {
	for _, d := range dirs {
		if name == d || strings.HasPrefix(name, d+"/") {
			return true
		}
	}
	return false
}

func snapshotPaths(visible []visibleEntry, host hostFiles, nested []string) []visibleEntry {
	var out []visibleEntry
	for _, e := range visible {
		if e.kind != 'f' && e.kind != 'l' {
			continue
		}
		if underAny(e.name, nested) || hasGitPart(e.name) {
			continue
		}
		if host.lists(e.name) {
			out = append(out, e)
		}
	}
	return out
}

func hasGitPart(name string) bool {
	for _, part := range strings.Split(name, "/") {
		if part == ".git" {
			return true
		}
	}
	return false
}

func HostGit(dir string, stdin io.Reader, args ...string) ([]byte, error) {
	return runHostRepoGitInput(dir, stdin, append([]string{"--literal-pathspecs"}, args...)...)
}

func IsNotAGitRepo(err error) bool { return notAGitRepo(err) }

func HostIgnoredNames(dir string, names []string) (map[string]struct{}, error) {
	if len(names) == 0 {
		return map[string]struct{}{}, nil
	}
	return gitIgnoredNames(dir, names)
}
