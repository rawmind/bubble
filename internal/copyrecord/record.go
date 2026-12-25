package copyrecord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"bubble/internal/readout"
)

const (
	dirsFile           = "dirs"
	listingFile        = "listing"
	pendingListingFile = "listing.pending"
	markerFile         = "apply-started"
	workspacePrefix    = "export-"
	emptyTreeSHA1      = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
	emptyTreeSHA256    = "6ef19b41225c5369f1c104d45d8d85efa9b057b53b14b4b9b939dd74decc5321"
	listingHeaderMagic = "bubble-listing 1"
)

var ErrNoRecord = errors.New("no copy record")

type Record struct {
	Dir          string
	Tree         string
	ObjectFormat string
	Git          bool
	HostCommit   string
	BubbleIgnore []string
	Time         string
	Dirs         map[string]struct{}
	Prefix       string
	Above        map[string][]byte
	gitPath      string
}

type Marker struct {
	Tree  string
	Patch string
}

func Open(dir string) (*Record, error) {
	data, err := os.ReadFile(filepath.Join(dir, copyRecordFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoRecord
	}
	if err != nil {
		return nil, fmt.Errorf("bubble: error: could not read the copy record: %w", err)
	}
	var meta copyRecordMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return nil, fmt.Errorf("bubble: error: the copy record %s cannot be read: %v", readout.Inline(filepath.Join(dir, copyRecordFile)), err)
	}
	if meta.Version != 2 && meta.Version != copyRecordVersion {
		return nil, ErrNoRecord
	}
	if (meta.ObjectFormat != "sha1" && meta.ObjectFormat != "sha256") || !isHexID(meta.Tree) {
		return nil, fmt.Errorf("bubble: error: the copy record %s is damaged", readout.Inline(filepath.Join(dir, copyRecordFile)))
	}
	gitPath, err := resolveHostGit()
	if err != nil {
		return nil, err
	}
	r := &Record{
		Dir:          dir,
		Tree:         meta.Tree,
		ObjectFormat: meta.ObjectFormat,
		Git:          meta.Git,
		HostCommit:   meta.HostCommit,
		BubbleIgnore: meta.BubbleIgnore,
		Time:         meta.Time,
		Prefix:       meta.Prefix,
		Above:        meta.Above,
		gitPath:      gitPath,
	}
	if meta.Version >= 3 {
		raw, err := os.ReadFile(filepath.Join(dir, dirsFile))
		if err != nil {
			return nil, fmt.Errorf("bubble: error: the copy record has no list of copied folders: %w", err)
		}
		r.Dirs = map[string]struct{}{}
		for _, name := range strings.Split(string(raw), "\x00") {
			if name != "" {
				r.Dirs[name] = struct{}{}
			}
		}
	}
	found, err := r.hasTree()
	if err != nil {
		return nil, fmt.Errorf("bubble: error: the copy record is there, but bubble could not check it: %s. The work in the sandbox is untouched. Check that git works on this Mac (`git --version`) and that you can write to the temp folder ($TMPDIR), then try again; do not run `bubble reset`, which would discard that work", strings.TrimPrefix(err.Error(), "bubble: error: "))
	}
	if !found {
		return nil, ErrNoRecord
	}
	return r, nil
}

func (r *Record) hasTree() (bool, error) {
	if _, err := os.ReadDir(filepath.Join(r.storeDir(), "objects")); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	ws, err := r.workspaceIn(os.TempDir())
	if err != nil {
		return false, err
	}
	defer ws.Close()
	out, err := ws.Git(strings.NewReader(r.Tree+"\n"), "cat-file", "--batch-check=%(objecttype)")
	if err != nil {
		return false, err
	}
	switch answer := strings.TrimSpace(string(out)); answer {
	case "tree":
		return true, nil
	case r.Tree + " missing":
		return false, nil
	default:
		return false, fmt.Errorf("git gave an answer bubble cannot read: %s", readout.Inline(answer))
	}
}

func CheckGit() error {
	gitPath, err := resolveHostGit()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	out, err := boundedCommand(ctx, gitPath, "--version").CombinedOutput()
	if err = explainTimeout(ctx, commandTimeout, err); err != nil {
		return fmt.Errorf("bubble: error: git does not work on this Mac, so nothing was copied and the sandbox was left as it is: %v: %s", err, readout.Inline(lastLine(strings.TrimSpace(string(out)))))
	}
	return nil
}

func (r *Record) EmptyTree() string {
	if r.ObjectFormat == "sha256" {
		return emptyTreeSHA256
	}
	return emptyTreeSHA1
}

func (r *Record) storeDir() string { return filepath.Join(r.Dir, copyRecordStoreDir) }

type Workspace struct {
	rec *Record
	tmp string
}

func (r *Record) Workspace() (*Workspace, error) { return r.workspaceIn(r.Dir) }

func (r *Record) SweepWorkspaces() { sweepWorkspaces(r.Dir) }

func (r *Record) workspaceIn(parent string) (*Workspace, error) {
	tmp, err := os.MkdirTemp(parent, workspacePrefix)
	if err != nil {
		return nil, fmt.Errorf("bubble: error: could not create a temp folder in %s: %w", parent, err)
	}
	for _, sub := range []string{"home", "objects", "work"} {
		if err := os.MkdirAll(filepath.Join(tmp, sub), 0o700); err != nil {
			os.RemoveAll(tmp)
			return nil, fmt.Errorf("bubble: error: could not create a temp folder in %s: %w", parent, err)
		}
	}
	return &Workspace{rec: r, tmp: tmp}, nil
}

func (w *Workspace) Close() { _ = os.RemoveAll(w.tmp) }

func (w *Workspace) Path(name string) string { return filepath.Join(w.tmp, name) }

func (w *Workspace) WorkTree() string { return filepath.Join(w.tmp, "work") }

func (w *Workspace) env(index string) []string {
	return []string{
		"PATH=" + copyRecordFixedPath,
		"HOME=" + filepath.Join(w.tmp, "home"),
		"LC_ALL=C",
		"GIT_DIR=" + w.rec.storeDir(),
		"GIT_INDEX_FILE=" + filepath.Join(w.tmp, index),
		"GIT_OBJECT_DIRECTORY=" + filepath.Join(w.tmp, "objects"),
		"GIT_ALTERNATE_OBJECT_DIRECTORIES=" + filepath.Join(w.rec.storeDir(), "objects"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_ATTR_NOSYSTEM=1",
		"GIT_NO_REPLACE_OBJECTS=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0",
		"GIT_LITERAL_PATHSPECS=1",
	}
}

func (w *Workspace) flags() []string {
	return append(append([]string{}, storeGitFlags...), "-c", "attr.tree="+w.rec.EmptyTree())
}

func (w *Workspace) Command(ctx context.Context, index string, args ...string) *exec.Cmd {
	cmd := boundedCommand(ctx, w.rec.gitPath, append(w.flags(), args...)...)
	cmd.Env = w.env(index)
	cmd.Dir = filepath.Join(w.tmp, "work")
	return cmd
}

func (w *Workspace) Git(stdin io.Reader, args ...string) ([]byte, error) {
	return w.GitIndex("index", stdin, args...)
}

func (w *Workspace) GitIndex(index string, stdin io.Reader, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	cmd := w.Command(ctx, index, args...)
	cmd.Stdin = stdin
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err = explainTimeout(ctx, commandTimeout, err); err != nil {
		return out, &GitError{Args: args, Err: err, Stderr: strings.TrimSpace(stderr.String())}
	}
	return out, nil
}

type GitError struct {
	Args   []string
	Err    error
	Stderr string
}

func (e *GitError) Error() string {
	return fmt.Sprintf("bubble: error: git %s failed: %v: %s", e.Args[0], e.Err, readout.Inline(lastLine(e.Stderr)))
}

func (e *GitError) Unwrap() error { return e.Err }

func (w *Workspace) Keep() error {
	src := filepath.Join(w.tmp, "objects")
	dst := filepath.Join(w.rec.storeDir(), "objects")
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil || rel == "." {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if _, err := os.Lstat(target); err == nil {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return writeFileAtomic(target, data)
	})
}

func (r *Record) listingHeader(tree string) string {
	return listingHeaderMagic + " " + tree + " " + r.Time + "\x00"
}

func (r *Record) SavedListing() ([]byte, bool) {
	data, err := os.ReadFile(filepath.Join(r.Dir, listingFile))
	if err != nil {
		return nil, false
	}
	rest, ok := bytes.CutPrefix(data, []byte(r.listingHeader(r.Tree)))
	if !ok {
		return nil, false
	}
	return rest, true
}

func (r *Record) SaveListing(data []byte) error {
	return writeFileAtomic(filepath.Join(r.Dir, listingFile), append([]byte(r.listingHeader(r.Tree)), data...))
}

func (r *Record) SavePendingListing(tree string, data []byte) error {
	return writeFileAtomic(filepath.Join(r.Dir, pendingListingFile), append([]byte(r.listingHeader(tree)), data...))
}

func (r *Record) ReadMarker() (*Marker, error) {
	data, err := os.ReadFile(filepath.Join(r.Dir, markerFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("bubble: error: could not read the apply marker: %w", err)
	}
	return parseMarker(data)
}

func parseMarker(data []byte) (*Marker, error) {
	line := strings.TrimSuffix(string(data), "\n")
	rest, ok := strings.CutPrefix(line, "apply started T1=")
	if !ok {
		return nil, fmt.Errorf("bubble: error: the apply marker is damaged")
	}
	tree, patch, ok := strings.Cut(rest, " patch=")
	if !ok || !isHexID(tree) || patch == "" {
		return nil, fmt.Errorf("bubble: error: the apply marker is damaged")
	}
	return &Marker{Tree: tree, Patch: patch}, nil
}

func (r *Record) WriteMarker(tree, patch string) error {
	if strings.ContainsAny(patch, "\n\x00") {
		return fmt.Errorf("bubble: error: the patch path %s cannot be recorded", readout.Inline(patch))
	}
	return writeFileAtomic(filepath.Join(r.Dir, markerFile), []byte("apply started T1="+tree+" patch="+patch+"\n"))
}

func (r *Record) RemoveMarker() error {
	if err := os.Remove(filepath.Join(r.Dir, markerFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("bubble: error: could not remove the apply marker: %w", err)
	}
	return syncDir(r.Dir)
}

func (r *Record) Advance(tree string) error {
	if !isHexID(tree) {
		return fmt.Errorf("bubble: internal error: cannot move the copy record to %q", tree)
	}
	data, err := os.ReadFile(filepath.Join(r.Dir, copyRecordFile))
	if err != nil {
		return fmt.Errorf("bubble: error: could not read the copy record: %w", err)
	}
	var meta copyRecordMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return fmt.Errorf("bubble: error: could not read the copy record: %w", err)
	}
	meta.Tree = tree
	out, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(r.Dir, copyRecordFile), append(out, '\n')); err != nil {
		return fmt.Errorf("bubble: error: could not move the copy record forward: %w", err)
	}
	pending := filepath.Join(r.Dir, pendingListingFile)
	if _, err := os.Lstat(pending); err == nil {
		if err := os.Rename(pending, filepath.Join(r.Dir, listingFile)); err != nil {
			_ = os.Remove(filepath.Join(r.Dir, listingFile))
		}
	} else {
		_ = os.Remove(filepath.Join(r.Dir, listingFile))
	}
	r.Tree = tree
	return syncDir(r.Dir)
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	_ = f.Sync()
	return nil
}

func clearExportState(dir string, notices io.Writer) {
	if data, err := os.ReadFile(filepath.Join(dir, markerFile)); err == nil {
		if m, err := parseMarker(data); err == nil {
			fmt.Fprintf(notices, "bubble: note: an earlier `bubble export --apply` did not finish; copying in again drops bubble's note of it, and the sandbox now holds the host's files. Its patch is still at %s\n", readout.Inline(m.Patch))
		}
	}
	for _, name := range []string{markerFile, listingFile, pendingListingFile} {
		_ = os.Remove(filepath.Join(dir, name))
	}
	sweepWorkspaces(dir)
}

func sweepWorkspaces(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), workspacePrefix) && e.IsDir() {
			_ = os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
}

func (r *Record) DropPendingListing() {
	_ = os.Remove(filepath.Join(r.Dir, pendingListingFile))
}
