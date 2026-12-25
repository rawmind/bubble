package hostexport

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"

	"bubble/internal/copyrecord"
	"bubble/internal/readout"
)

const maxHostPathBytes = 1023

type HostCheckError struct {
	Name   string
	Reason string
}

func (e *HostCheckError) Error() string {
	return fmt.Sprintf("bubble: error: the patch cannot be applied safely: %s %s. Nothing was written", strconv.Quote(e.Name), e.Reason)
}

type HostCheck struct {
	RepoDir    string
	Format     string
	CopiedDirs map[string]struct{}
	T0         map[string]TreeEntry
	T1         map[string]TreeEntry
	Hidden     func(name string) bool
}

func CheckHost(repoDir string, copiedDirs map[string]struct{}, t0 map[string]TreeEntry, changes []Change) error {
	return HostCheck{RepoDir: repoDir, CopiedDirs: copiedDirs, T0: t0}.Check(changes)
}

const handAppliedRemedy = "If it comes from the last patch bubble wrote, and you applied that by hand, run `bubble export --pending=applied` first."

const addConflictRemedy = handAppliedRemedy + " If the host holds another version, move that aside and export again. Or `bubble run --sync` or `bubble reset` copies the host in again; both discard every sandbox change that is not on the host"

type HostNames struct {
	root string
	dirs map[string]map[string]struct{}
}

func NewHostNames(repoDir string) *HostNames {
	return &HostNames{root: repoDir, dirs: map[string]map[string]struct{}{}}
}

func (h *HostNames) Has(name string) bool {
	dir := h.root
	for _, part := range strings.Split(name, "/") {
		names, read := h.dirs[dir]
		if !read {
			var entries []os.DirEntry
			if info, err := os.Lstat(dir); err == nil && (info.IsDir() || dir == h.root) {
				entries, _ = os.ReadDir(dir)
			}
			names = make(map[string]struct{}, len(entries))
			for _, e := range entries {
				names[e.Name()] = struct{}{}
			}
			h.dirs[dir] = names
		}
		if _, ok := names[part]; !ok {
			return false
		}
		dir = filepath.Join(dir, part)
	}
	return true
}

func HasExactName(repoDir, name string) bool {
	return NewHostNames(repoDir).Has(name)
}

func hostLstat(repoDir, name string) (fs.FileInfo, error) {
	path := repoDir
	parts := strings.Split(name, "/")
	for i, part := range parts {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if err != nil || i == len(parts)-1 {
			return info, err
		}
		if !info.IsDir() {
			break
		}
	}
	return nil, &fs.PathError{Op: "lstat", Path: filepath.Join(repoDir, name), Err: fs.ErrNotExist}
}

func (h HostCheck) alreadyOnHost(name string) bool {
	after, ok := h.T1[name]
	if !ok || h.Format == "" {
		return false
	}
	if h.Hidden != nil && h.Hidden(name) {
		return false
	}
	if !HasExactName(h.RepoDir, name) {
		return false
	}
	return HostState(h.RepoDir, h.Format, name, nil, &after) == "new"
}

func (h HostCheck) replacedOnHost(name string, deleted map[string]bool) bool {
	before, ok := h.T0[name]
	if !ok || !deleted[name] || h.Format == "" {
		return false
	}
	return HostState(h.RepoDir, h.Format, name, &before, nil) == "old"
}

func (h HostCheck) folderLeftOnHost(name string, deleted map[string]bool) (left string, isFolder bool, err error) {
	if !HasExactName(h.RepoDir, name) {
		return "", false, fmt.Errorf("not the same name")
	}
	var folders []string
	emptied := map[string]bool{name: true}
	err = filepath.WalkDir(filepath.Join(h.RepoDir, name), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(h.RepoDir, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			folders = append(folders, rel)
			return nil
		}
		if !deleted[rel] {
			left = rel
			return fs.SkipAll
		}
		for dir := filepath.Dir(rel); !emptied[dir]; dir = filepath.Dir(dir) {
			emptied[dir] = true
		}
		return nil
	})
	if err != nil || left != "" {
		return left, false, err
	}
	for _, dir := range folders {
		if !emptied[dir] {
			return dir, true, nil
		}
	}
	return "", false, nil
}

func (h HostCheck) Check(changes []Change) error {
	repoDir := h.RepoDir
	deleted := map[string]bool{}
	for _, c := range changes {
		if c.Status == 'D' {
			deleted[c.Name] = true
		}
	}
	for _, c := range changes {
		if c.Status != 'A' {
			if _, ok := h.T0[c.Name]; !ok {
				return fmt.Errorf("bubble: internal error: the patch changes %q, which was never copied in", c.Name)
			}
		}
		parts := strings.Split(c.Name, "/")
		uncopied := ""
		for i := 1; i < len(parts); i++ {
			dir := strings.Join(parts[:i], "/")
			info, err := os.Lstat(filepath.Join(repoDir, dir))
			if errors.Is(err, fs.ErrNotExist) {
				break
			}
			if err != nil {
				return &HostCheckError{Name: c.Name, Reason: "could not be checked on the host: " + plainCause(err)}
			}
			if !info.IsDir() {
				if h.replacedOnHost(dir, deleted) {
					break
				}
				return &HostCheckError{Name: c.Name, Reason: fmt.Sprintf("goes through %s, which on the host is not a folder (a file or a symlink stands there). %s", strconv.Quote(dir), handAppliedRemedy)}
			}
			if c.Status == 'A' && uncopied == "" {
				if _, copied := h.CopiedDirs[dir]; !copied {
					uncopied = dir
				}
			}
		}
		if c.Status != 'A' {
			continue
		}
		if len(repoDir)+1+len(c.Name) > maxHostPathBytes {
			return &HostCheckError{Name: c.Name, Reason: fmt.Sprintf("would be longer than %d bytes with the host folder in front", maxHostPathBytes)}
		}
		info, err := hostLstat(repoDir, c.Name)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return &HostCheckError{Name: c.Name, Reason: "could not be checked on the host: " + plainCause(err)}
		}
		if err == nil && h.alreadyOnHost(c.Name) {
			continue
		}
		if err == nil && info.IsDir() && uncopied == "" {
			if _, copied := h.CopiedDirs[c.Name]; copied {
				left, isFolder, werr := h.folderLeftOnHost(c.Name, deleted)
				if werr == nil && left == "" {
					continue
				}
				if werr == nil && isFolder {
					return &HostCheckError{Name: c.Name, Reason: fmt.Sprintf("is a new file in the sandbox where the host has a folder, and that folder still holds the folder %s, which has no files in it, so a patch cannot delete it. Delete it on the host, with any empty folders in it, then export again", strconv.Quote(left))}
				}
				if werr == nil {
					return &HostCheckError{Name: c.Name, Reason: fmt.Sprintf("is a new file in the sandbox where the host has a folder, and that folder still holds %s, which the patch does not delete. Move it out of that folder on the host, then export again. %s", strconv.Quote(left), addConflictRemedy)}
				}
			}
		}
		if uncopied != "" {
			return &HostCheckError{Name: c.Name, Reason: fmt.Sprintf("would be added inside %s, a folder on the host that was not copied into the sandbox. %s", strconv.Quote(uncopied), addConflictRemedy)}
		}
		if err == nil {
			return &HostCheckError{Name: c.Name, Reason: "is a new file in the sandbox, but the host already has a file or folder of that name (in some letter case or Unicode form) that was not copied in and does not hold what the patch adds. " + addConflictRemedy}
		}
	}
	return checkNamesFit(changes)
}

func plainCause(err error) string {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		err = pathErr.Err
	}
	return readout.Inline(err.Error())
}

func isASCII(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return r >= utf8.RuneSelf }) < 0
}

func checkNamesFit(changes []Change) error {
	dir := ""
	tried := map[string]bool{}
	for _, c := range changes {
		if c.Status != 'A' || isASCII(c.Name) {
			continue
		}
		for _, part := range strings.Split(c.Name, "/") {
			if tried[part] || isASCII(part) {
				continue
			}
			tried[part] = true
			if dir == "" {
				made, err := os.MkdirTemp("", "bubble-names-")
				if err != nil {
					return fmt.Errorf("bubble: error: could not create a temp folder to check the new file names: %w", err)
				}
				defer os.RemoveAll(made)
				dir = made
			}
			path := filepath.Join(dir, part)
			if err := os.Mkdir(path, 0o700); err != nil {
				return &HostCheckError{Name: c.Name, Reason: fmt.Sprintf("has %s in its path, a name this Mac cannot store (%s). Rename it in the sandbox, then export again", strconv.Quote(part), plainCause(err))}
			}
			if err := os.Remove(path); err != nil {
				return fmt.Errorf("bubble: error: could not check the new file names: %s", plainCause(err))
			}
		}
	}
	return nil
}

type Unrecoverable struct {
	Name  string
	State string
}

const (
	StateUntracked   = "untracked"
	StateUncommitted = "uncommitted changes"
	StateNoRepo      = "not in a git repo"
)

func DeletionGuard(repoDir, format string, isGit bool, deleted []string) ([]Unrecoverable, error) {
	if len(deleted) == 0 {
		return nil, nil
	}
	var sorted []string
	for _, d := range deleted {
		if _, err := hostLstat(repoDir, d); err == nil {
			sorted = append(sorted, d)
		}
	}
	sort.Strings(sorted)
	if len(sorted) == 0 {
		return nil, nil
	}
	var out []Unrecoverable
	if !isGit {
		for _, d := range sorted {
			out = append(out, Unrecoverable{Name: d, State: StateNoRepo})
		}
		return out, nil
	}
	head, err := lsEntries(repoDir, sorted, "ls-tree", "-z", "HEAD", "--")
	if err != nil {
		if _, verr := copyrecord.HostGit(repoDir, nil, "rev-parse", "--verify", "-q", "HEAD"); verr != nil {
			head = map[string]TreeEntry{}
		} else {
			return nil, fmt.Errorf("bubble: error: could not read the host commit of %s: %v", readout.Inline(repoDir), err)
		}
	}
	index, err := lsEntries(repoDir, sorted, "ls-files", "-z", "--stage", "--")
	if err != nil {
		return nil, fmt.Errorf("bubble: error: could not read the git index of %s: %v", readout.Inline(repoDir), err)
	}
	for _, d := range sorted {
		h, inHead := head[d]
		if !inHead {
			out = append(out, Unrecoverable{Name: d, State: StateUntracked})
			continue
		}
		if ix, ok := index[d]; !ok || ix != h {
			out = append(out, Unrecoverable{Name: d, State: StateUncommitted})
			continue
		}
		mode, id, err := hashHostFile(repoDir, d, format)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || mode != h.Mode || id != h.ID {
			out = append(out, Unrecoverable{Name: d, State: StateUncommitted})
		}
	}
	return out, nil
}

func lsEntries(repoDir string, names []string, args ...string) (map[string]TreeEntry, error) {
	entries := map[string]TreeEntry{}
	for start := 0; start < len(names); start += 500 {
		end := min(start+500, len(names))
		out, err := copyrecord.HostGit(repoDir, nil, append(append([]string{}, args...), names[start:end]...)...)
		if err != nil {
			return nil, err
		}
		for _, rec := range strings.Split(string(out), "\x00") {
			meta, name, ok := strings.Cut(rec, "\t")
			if !ok {
				continue
			}
			f := strings.Fields(meta)
			switch {
			case len(f) == 3 && f[1] == "blob":
				entries[name] = TreeEntry{Mode: f[0], ID: f[2]}
			case len(f) == 3 && f[2] == "0" && isHexID(f[1]):
				entries[name] = TreeEntry{Mode: f[0], ID: f[1]}
			case len(f) == 3:
				entries[name] = TreeEntry{Mode: f[0], ID: "stage-" + f[2]}
			}
		}
	}
	return entries, nil
}

func hashHostFile(repoDir, name, format string) (string, string, error) {
	path := filepath.Join(repoDir, name)
	info, err := hostLstat(repoDir, name)
	if err != nil {
		return "", "", err
	}
	h := newHash(format)
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		target, err := os.Readlink(path)
		if err != nil {
			return "", "", err
		}
		fmt.Fprintf(h, "blob %d\x00%s", len(target), target)
		return ModeLink, hex.EncodeToString(h.Sum(nil)), nil
	case info.Mode().IsRegular():
		f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return "", "", err
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() {
			return "", "", fmt.Errorf("%s changed while bubble read it", path)
		}
		fmt.Fprintf(h, "blob %d\x00", st.Size())
		n, err := io.Copy(h, f)
		if err != nil || n != st.Size() {
			return "", "", fmt.Errorf("%s changed while bubble read it", path)
		}
		mode := ModeFile
		if st.Mode().Perm()&0o100 != 0 {
			mode = ModeExec
		}
		return mode, hex.EncodeToString(h.Sum(nil)), nil
	default:
		return "other", "", nil
	}
}

func HostMark(repoDir, format, name string) string {
	if info, err := hostLstat(repoDir, name); err == nil && info.IsDir() {
		return MarkMissing
	}
	mode, id, err := hashHostFile(repoDir, name, format)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return MarkMissing
	case err != nil:
		return MarkUnreadable
	}
	return mode + " " + id
}

const (
	MarkMissing    = "missing"
	MarkUnreadable = "unreadable"
)

func MarkState(mark string, before, after *TreeEntry) string {
	switch {
	case mark == MarkMissing:
		if after == nil {
			return "new"
		}
		if before == nil {
			return "old"
		}
		return "missing"
	case mark == MarkUnreadable:
		return "unreadable"
	case after != nil && mark == after.Mode+" "+after.ID:
		return "new"
	case before != nil && mark == before.Mode+" "+before.ID:
		return "old"
	}
	return "other"
}

func HostState(repoDir, format, name string, before, after *TreeEntry) string {
	return MarkState(HostMark(repoDir, format, name), before, after)
}

func AttributeHint(repoDir string, names []string) string {
	var stdin bytes.Buffer
	for _, n := range names {
		stdin.WriteString(n)
		stdin.WriteByte(0)
	}
	var found []string
	if len(names) > 0 {
		out, err := copyrecord.HostGit(repoDir, &stdin, "check-attr", "-z", "--stdin", "text", "eol", "filter", "crlf", "ident", "working-tree-encoding")
		if err == nil {
			parts := strings.Split(string(out), "\x00")
			seen := map[string]bool{}
			for i := 0; i+2 < len(parts); i += 3 {
				if parts[i+2] != "unspecified" && !seen[parts[i]] {
					seen[parts[i]] = true
					found = append(found, strconv.Quote(parts[i])+" ("+parts[i+1]+"="+readout.Inline(parts[i+2])+")")
				}
			}
		}
	}
	var hints []string
	if len(found) > 0 {
		if len(found) > 5 {
			found = append(found[:5], fmt.Sprintf("and %d more", len(found)-5))
		}
		hints = append(hints, "git attributes on the host change how these files are written: "+strings.Join(found, ", "))
	}
	if out, err := copyrecord.HostGit(repoDir, nil, "config", "--get", "core.autocrlf"); err == nil {
		if v := strings.TrimSpace(string(out)); v == "true" || v == "input" {
			hints = append(hints, "the host sets core.autocrlf="+v)
		}
	}
	if len(hints) == 0 {
		return ""
	}
	return "; " + strings.Join(hints, "; ") + ", which can make the patch not apply"
}
