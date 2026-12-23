package copyrecord

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"bubble/internal/readout"
)

type snapshotResult struct {
	files   []snapshotFile
	tree    string
	changed []string
	err     error
}

func buildSnapshot(store *snapshotStore, host hostFiles, source string, visible []visibleEntry) snapshotResult {
	var res snapshotResult
	paths := snapshotPaths(visible, host, nestedRepos(visible, host.gitlinks))
	files, changed, err := store.importBlobs(source, paths)
	if err != nil {
		return snapshotResult{err: err}
	}
	res.files, res.changed = files, changed
	if len(changed) > 0 {
		return res
	}
	tree, err := store.writeTree(files)
	if err != nil {
		return snapshotResult{err: err}
	}
	res.tree = tree
	return res
}

type snapshotStore struct {
	dir     string
	gitDir  string
	tmp     string
	gitPath string
}

func resolveHostGit() (string, error) {
	p, err := exec.LookPath("git")
	if err != nil {
		return "", fmt.Errorf("bubble: error: git is not installed on the host: %w", err)
	}
	return filepath.Abs(p)
}

func prepareSnapshotStore(recordDir, objectFormat string) (*snapshotStore, error) {
	gitPath, err := resolveHostGit()
	if err != nil {
		return nil, err
	}
	if objectFormat != "sha1" && objectFormat != "sha256" {
		return nil, fmt.Errorf("bubble: error: unknown object format %s for the copy record", readout.Inline(objectFormat))
	}
	if err := os.MkdirAll(recordDir, 0o700); err != nil {
		return nil, fmt.Errorf("bubble: error: could not create the copy record folder: %w", err)
	}
	tmp := filepath.Join(recordDir, "tmp")
	if err := os.MkdirAll(filepath.Join(tmp, "home"), 0o700); err != nil {
		return nil, fmt.Errorf("bubble: error: could not create a temp folder for the copy record: %w", err)
	}
	s := &snapshotStore{dir: recordDir, gitDir: filepath.Join(recordDir, copyRecordStoreDir), tmp: tmp, gitPath: gitPath}
	if err := os.RemoveAll(s.gitDir); err != nil {
		s.close()
		return nil, fmt.Errorf("bubble: error: could not replace the copy record store: %w", err)
	}
	if _, err := s.run(nil, false, "init", "-q", "--bare", "--template=", "--object-format="+objectFormat, s.gitDir); err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

func (s *snapshotStore) close() {
	_ = os.RemoveAll(s.tmp)
}

func (s *snapshotStore) env(withGitDir bool) []string {
	env := []string{
		"PATH=" + copyRecordFixedPath,
		"HOME=" + filepath.Join(s.tmp, "home"),
		"LC_ALL=C",
		"GIT_INDEX_FILE=" + filepath.Join(s.tmp, "index"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_ATTR_NOSYSTEM=1",
		"GIT_NO_REPLACE_OBJECTS=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0",
		"GIT_LITERAL_PATHSPECS=1",
	}
	if withGitDir {
		env = append(env, "GIT_DIR="+s.gitDir)
	}
	return env
}

var storeGitFlags = []string{
	"--no-pager",
	"-c", "core.hooksPath=/dev/null",
	"-c", "core.fsmonitor=false",
	"-c", "core.attributesFile=/dev/null",
	"-c", "core.ignoreCase=false",
	"-c", "core.precomposeUnicode=false",
	"-c", "core.protectHFS=true",
	"-c", "core.protectNTFS=true",
	"-c", "core.quotePath=true",
}

func (s *snapshotStore) command(ctx context.Context, withGitDir bool, args ...string) *exec.Cmd {
	cmd := boundedCommand(ctx, s.gitPath, append(append([]string{}, storeGitFlags...), args...)...)
	cmd.Env = s.env(withGitDir)
	cmd.Dir = s.tmp
	return cmd
}

func (s *snapshotStore) run(stdin io.Reader, withGitDir bool, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	cmd := s.command(ctx, withGitDir, args...)
	cmd.Stdin = stdin
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err = explainTimeout(ctx, commandTimeout, err); err != nil {
		return out, fmt.Errorf("bubble: error: git %s failed in the copy record: %v: %s", args[0], err, readout.Inline(strings.TrimSpace(stderr.String())))
	}
	return out, nil
}

func writeInfoExclude(gitDir string, data []byte) error {
	if err := os.MkdirAll(filepath.Join(gitDir, "info"), 0o700); err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(gitDir, "info", "exclude"), data)
}

func hostInfoExclude(source string) ([]byte, error) {
	out, err := runHostRepoGit(source, "rev-parse", "--git-path", "info/exclude")
	if err != nil {
		return nil, nil
	}
	p := strings.TrimSpace(string(out))
	if p == "" {
		return nil, nil
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(source, p)
	}
	return readOptionalFile(p)
}

func readOptionalFile(p string) ([]byte, error) {
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("bubble: error: could not read %s: %w", readout.Inline(p), err)
	}
	return data, nil
}

func (s *snapshotStore) importBlobs(source string, paths []visibleEntry) ([]snapshotFile, []string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	marks := filepath.Join(s.tmp, "marks")
	cmd := s.command(ctx, true, "fast-import", "--quiet", "--done", "--export-marks="+marks)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, fmt.Errorf("bubble: error: could not start git fast-import for the copy record: %w", err)
	}
	w := bufio.NewWriterSize(stdin, 1<<20)
	var changed []string
	var writeErr error
	for i, e := range paths {
		ok, err := writeBlob(w, i+1, source, e)
		if err != nil {
			writeErr = err
			break
		}
		if !ok {
			changed = append(changed, e.name)
		}
	}
	if writeErr == nil {
		_, writeErr = w.WriteString("done\n")
	}
	if writeErr == nil {
		writeErr = w.Flush()
	}
	_ = stdin.Close()
	waitErr := explainTimeout(ctx, commandTimeout, cmd.Wait())
	if writeErr != nil {
		return nil, nil, fmt.Errorf("bubble: error: could not store the copy record: %v: %s", writeErr, readout.Inline(strings.TrimSpace(stderr.String())))
	}
	if waitErr != nil {
		return nil, nil, fmt.Errorf("bubble: error: git fast-import failed for the copy record: %v: %s", waitErr, readout.Inline(strings.TrimSpace(stderr.String())))
	}
	ids, err := readMarks(marks, len(paths))
	if err != nil {
		return nil, nil, err
	}
	files := make([]snapshotFile, len(paths))
	for i, e := range paths {
		files[i] = snapshotFile{entry: e, blob: ids[i+1]}
	}
	return files, changed, nil
}

func writeBlob(w *bufio.Writer, mark int, source string, e visibleEntry) (bool, error) {
	full := filepath.Join(source, e.name)
	if e.kind == 'l' {
		target, err := os.Readlink(full)
		if err != nil {
			return false, writeBlobBytes(w, mark, nil)
		}
		return int64(len(target)) == e.size, writeBlobBytes(w, mark, []byte(target))
	}
	f, err := os.OpenFile(full, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false, writeBlobBytes(w, mark, nil)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.ModTime().Unix() != e.mtime {
		return false, writeBlobBytes(w, mark, nil)
	}
	if _, err := fmt.Fprintf(w, "blob\nmark :%d\ndata %d\n", mark, e.size); err != nil {
		return false, err
	}
	return copyBlobData(w, f, e.size)
}

func copyBlobData(w *bufio.Writer, r io.Reader, size int64) (bool, error) {
	n, err := io.Copy(w, io.LimitReader(r, size))
	if err != nil {
		return false, err
	}
	if n != size {
		if _, err := w.Write(make([]byte, size-n)); err != nil {
			return false, err
		}
		_, err := w.WriteString("\n")
		return false, err
	}
	extra, _ := r.Read(make([]byte, 1))
	if _, err := w.WriteString("\n"); err != nil {
		return false, err
	}
	return extra == 0, nil
}

func writeBlobBytes(w *bufio.Writer, mark int, data []byte) error {
	if _, err := fmt.Fprintf(w, "blob\nmark :%d\ndata %d\n", mark, len(data)); err != nil {
		return err
	}
	if _, err := w.Write(data); err != nil {
		return err
	}
	_, err := w.WriteString("\n")
	return err
}

func readMarks(path string, n int) (map[int]string, error) {
	data, err := os.ReadFile(path)
	if err != nil && !(n == 0 && errors.Is(err, os.ErrNotExist)) {
		return nil, fmt.Errorf("bubble: error: could not read the blob ids of the copy record: %w", err)
	}
	ids := make(map[int]string, n)
	for _, line := range strings.Split(string(data), "\n") {
		mark, id, ok := strings.Cut(line, " ")
		if !ok || !strings.HasPrefix(mark, ":") {
			continue
		}
		k, err := strconv.Atoi(mark[1:])
		if err != nil {
			continue
		}
		ids[k] = id
	}
	for i := 1; i <= n; i++ {
		if !isHexID(ids[i]) {
			return nil, fmt.Errorf("bubble: error: git fast-import gave no blob id for file %d of the copy record", i)
		}
	}
	return ids, nil
}

func isHexID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func snapshotMode(e visibleEntry) string {
	switch {
	case e.kind == 'l':
		return "120000"
	case e.exec:
		return "100755"
	default:
		return "100644"
	}
}

func (s *snapshotStore) writeTree(files []snapshotFile) (string, error) {
	var info bytes.Buffer
	for _, f := range files {
		fmt.Fprintf(&info, "%s %s\t%s\x00", snapshotMode(f.entry), f.blob, f.entry.name)
	}
	_ = os.Remove(filepath.Join(s.tmp, "index"))
	if _, err := s.run(&info, true, "update-index", "-z", "--add", "--index-info"); err != nil {
		return "", err
	}
	staged, err := s.run(nil, true, "ls-files", "-z", "--stage")
	if err != nil {
		return "", err
	}
	if err := checkStagedExactly(staged, files); err != nil {
		return "", err
	}
	out, err := s.run(nil, true, "write-tree")
	if err != nil {
		return "", err
	}
	tree := strings.TrimSpace(string(out))
	if !isHexID(tree) {
		return "", fmt.Errorf("bubble: error: git write-tree gave no tree id for the copy record")
	}
	return tree, nil
}

func checkStagedExactly(staged []byte, files []snapshotFile) error {
	want := make(map[string]string, len(files))
	for _, f := range files {
		want[f.entry.name] = snapshotMode(f.entry) + " " + f.blob + " 0"
	}
	got := 0
	for _, rec := range strings.Split(string(staged), "\x00") {
		if rec == "" {
			continue
		}
		meta, name, ok := strings.Cut(rec, "\t")
		if !ok || want[name] != meta {
			return fmt.Errorf("bubble: error: the copy record staged %q, which bubble did not mean to stage", name)
		}
		got++
	}
	if got != len(files) {
		return fmt.Errorf("bubble: error: the copy record staged %d files instead of %d", got, len(files))
	}
	return nil
}
