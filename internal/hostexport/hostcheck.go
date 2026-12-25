package hostexport

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"bubble/internal/copyrecord"
	"bubble/internal/readout"
)

const maxHostPathBytes = 1023

type Change struct {
	Status byte
	Name   string
}

func NameStatus(ws *copyrecord.Workspace, t0, t1 string) ([]Change, error) {
	out, err := ws.Git(nil, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--name-status", "-z", t0, t1)
	if err != nil {
		return nil, err
	}
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if len(fields) == 1 && fields[0] == "" {
		return nil, nil
	}
	if len(fields)%2 != 0 {
		return nil, fmt.Errorf("bubble: error: git diff --name-status gave output bubble cannot read")
	}
	changes := make([]Change, 0, len(fields)/2)
	for i := 0; i < len(fields); i += 2 {
		status := fields[i]
		if len(status) != 1 || strings.IndexByte("AMDT", status[0]) < 0 {
			return nil, fmt.Errorf("bubble: error: git diff reported the change %q for %q, which an export never makes", status, fields[i+1])
		}
		changes = append(changes, Change{Status: status[0], Name: fields[i+1]})
	}
	return changes, nil
}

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

const addConflictRemedy = "If it comes from a patch you applied by hand, or you made it on the host since the copy, the sandbox and the host have drifted apart: `bubble run --sync` or `bubble reset` copies the host in again, and both discard every sandbox change that is not on the host"

func HasExactName(repoDir, name string) bool {
	dir := repoDir
	for _, part := range strings.Split(name, "/") {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return false
		}
		found := false
		for _, e := range entries {
			if e.Name() == part {
				found = true
				break
			}
		}
		if !found {
			return false
		}
		dir = filepath.Join(dir, part)
	}
	return true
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
				return &HostCheckError{Name: c.Name, Reason: fmt.Sprintf("could not be checked on the host: %v", err)}
			}
			if !info.IsDir() {
				if h.replacedOnHost(dir, deleted) {
					break
				}
				return &HostCheckError{Name: c.Name, Reason: fmt.Sprintf("goes through %s, which on the host is not a folder (a file or a symlink stands there)", strconv.Quote(dir))}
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
			return &HostCheckError{Name: c.Name, Reason: fmt.Sprintf("could not be checked on the host: %v", err)}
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
					return &HostCheckError{Name: c.Name, Reason: fmt.Sprintf("is a new file in the sandbox where the host has a folder, and that folder still holds %s, which the patch does not delete. %s", strconv.Quote(left), addConflictRemedy)}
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

func newHash(format string) hash.Hash {
	if format == "sha256" {
		return sha256.New()
	}
	return sha1.New()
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

func BlobID(format string, data []byte) string {
	h := newHash(format)
	fmt.Fprintf(h, "blob %d\x00", len(data))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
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

var diffFlags = []string{"diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--no-color", "--full-index", "--src-prefix=a/", "--dst-prefix=b/"}

type capped struct {
	buf      bytes.Buffer
	limit    int
	exceeded bool
}

func (c *capped) Write(p []byte) (int, error) {
	if c.exceeded || c.buf.Len()+len(p) > c.limit {
		c.exceeded = true
		return 0, fmt.Errorf("patch too large")
	}
	return c.buf.Write(p)
}

func Diff(ws *copyrecord.Workspace, t0, t1 string, limit int) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), importTimeout)
	defer cancel()
	cmd := ws.Command(ctx, "index", append(append([]string{}, diffFlags...), "--binary", t0, t1)...)
	out := &capped{limit: limit}
	var stderr bytes.Buffer
	cmd.Stdout = out
	cmd.Stderr = &stderr
	err := cmd.Run()
	if out.exceeded {
		return nil, fmt.Errorf("bubble: error: the patch is larger than %d bytes; nothing was written", limit)
	}
	if err != nil {
		return nil, fmt.Errorf("bubble: error: git diff failed: %v: %s", err, readout.Inline(strings.TrimSpace(stderr.String())))
	}
	patch := out.buf.Bytes()
	if err := RefuseCopiesAndRenames(patch); err != nil {
		return nil, err
	}
	return patch, nil
}

func DiffStat(ws *copyrecord.Workspace, t0, t1, kind string) (string, error) {
	out, err := ws.Git(nil, append(append([]string{}, diffFlags...), kind, t0, t1)...)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(out), "\n"), nil
}

func RefuseCopiesAndRenames(patch []byte) error {
	for _, line := range bytes.Split(patch, []byte("\n")) {
		if bytes.HasPrefix(line, []byte("copy from ")) || bytes.HasPrefix(line, []byte("rename from ")) {
			return fmt.Errorf("bubble: internal error: the patch names a file to copy or rename (%s); nothing was written", readout.Inline(string(line)))
		}
	}
	return nil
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
					found = append(found, strconv.Quote(parts[i])+" ("+parts[i+1]+"="+parts[i+2]+")")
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
