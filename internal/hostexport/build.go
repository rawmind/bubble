package hostexport

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"bubble/internal/copyrecord"
	"bubble/internal/readout"
)

var importTimeout = 30 * time.Minute

type Importer struct {
	ws     *copyrecord.Workspace
	cmd    *exec.Cmd
	cancel context.CancelFunc
	ctx    context.Context
	stdin  io.WriteCloser
	w      *bufio.Writer
	stderr bytes.Buffer
	marks  string
	n      int
	failed error
}

func gitFailure(ctx context.Context, command string, err error, stderr string) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("bubble: error: git %s did not finish within %s, so bubble stopped waiting", command, importTimeout)
	}
	detail := ""
	for _, line := range strings.Split(stderr, "\n") {
		if strings.HasPrefix(line, "fatal: ") || (detail == "" && line != "") {
			detail = ": " + strings.ToValidUTF8(readout.Inline(line[:min(len(line), 300)]), "")
		}
	}
	return fmt.Errorf("bubble: error: git %s failed: %w%s", command, err, detail)
}

func StartImport(ws *copyrecord.Workspace) (*Importer, error) {
	ctx, cancel := context.WithTimeout(context.Background(), importTimeout)
	im := &Importer{ws: ws, ctx: ctx, cancel: cancel, marks: ws.Path(fmt.Sprintf("marks-%d", time.Now().UnixNano()))}
	im.cmd = ws.Command(ctx, "index", "fast-import", "--quiet", "--done", "--export-marks="+im.marks)
	im.cmd.Stderr = &im.stderr
	stdin, err := im.cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	if err := im.cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("bubble: error: could not start git fast-import: %w", err)
	}
	im.stdin = stdin
	im.w = bufio.NewWriterSize(stdin, 1<<20)
	return im, nil
}

func (im *Importer) Add(r io.Reader, size int64) (int, error) {
	if im.failed != nil {
		return 0, im.failed
	}
	im.n++
	if _, err := fmt.Fprintf(im.w, "blob\nmark :%d\ndata %d\n", im.n, size); err != nil {
		return 0, im.fail(err)
	}
	n, err := io.Copy(im.w, io.LimitReader(r, size))
	if err == nil && n != size {
		err = io.ErrUnexpectedEOF
	}
	if err == nil {
		_, err = im.w.WriteString("\n")
	}
	if err != nil {
		return 0, im.fail(err)
	}
	return im.n, nil
}

func (im *Importer) fail(err error) error {
	if errors.Is(err, syscall.EPIPE) || errors.Is(im.ctx.Err(), context.DeadlineExceeded) {
		_ = im.stdin.Close()
		waitErr := im.wait()
		im.failed = gitFailure(im.ctx, "fast-import", cmp.Or(waitErr, err), im.stderr.String())
		return im.failed
	}
	im.failed = fmt.Errorf("bubble: error: could not pass the files to git fast-import: %w", err)
	return err
}

func (im *Importer) wait() error {
	err := im.cmd.Wait()
	im.ws.RemoveCrashReport(im.cmd.Process.Pid)
	return err
}

func (im *Importer) Abort() {
	im.cancel()
	_ = im.wait()
}

func (im *Importer) Finish() (map[int]string, error) {
	if im.failed != nil {
		im.Abort()
		return nil, im.failed
	}
	defer im.cancel()
	_, writeErr := im.w.WriteString("done\n")
	if writeErr == nil {
		writeErr = im.w.Flush()
	}
	_ = im.stdin.Close()
	waitErr := im.wait()
	if errors.Is(waitErr, exec.ErrWaitDelay) {
		waitErr = nil
	}
	if err := cmp.Or(waitErr, writeErr); err != nil {
		return nil, gitFailure(im.ctx, "fast-import", err, im.stderr.String())
	}
	data, err := os.ReadFile(im.marks)
	if err != nil && !(im.n == 0 && errors.Is(err, os.ErrNotExist)) {
		return nil, fmt.Errorf("bubble: error: could not read the blob ids from git fast-import: %w", err)
	}
	ids := make(map[int]string, im.n)
	for _, line := range strings.Split(string(data), "\n") {
		mark, id, ok := strings.Cut(line, " ")
		if !ok || !strings.HasPrefix(mark, ":") {
			continue
		}
		k, err := strconv.Atoi(mark[1:])
		if err == nil && isHexID(id) {
			ids[k] = id
		}
	}
	for i := 1; i <= im.n; i++ {
		if ids[i] == "" {
			return nil, fmt.Errorf("bubble: error: git fast-import gave no blob id for blob %d", i)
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

func LoadTree(ws *copyrecord.Workspace, tree string) (map[string]TreeEntry, error) {
	out, err := ws.Git(nil, "ls-tree", "-r", "-z", "--full-tree", tree)
	if err != nil {
		return nil, err
	}
	entries := map[string]TreeEntry{}
	for _, rec := range strings.Split(string(out), "\x00") {
		if rec == "" {
			continue
		}
		meta, name, ok := strings.Cut(rec, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 || fields[1] != "blob" || !isHexID(fields[2]) {
			return nil, fmt.Errorf("bubble: error: the copy record holds an entry bubble cannot read: %q", rec)
		}
		switch fields[0] {
		case ModeFile, ModeExec, ModeLink:
		default:
			return nil, fmt.Errorf("bubble: error: the copy record holds %q with mode %s", name, fields[0])
		}
		entries[name] = TreeEntry{Mode: fields[0], ID: fields[2]}
	}
	return entries, nil
}

func BlobSizes(ws *copyrecord.Workspace, tree string) (map[string]int64, error) {
	out, err := ws.Git(nil, "ls-tree", "-r", "-z", "-l", "--full-tree", tree)
	if err != nil {
		return nil, err
	}
	sizes := map[string]int64{}
	for _, rec := range strings.Split(string(out), "\x00") {
		meta, name, ok := strings.Cut(rec, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 4 {
			continue
		}
		if n, err := strconv.ParseInt(fields[3], 10, 64); err == nil {
			sizes[name] = n
		}
	}
	return sizes, nil
}

func zeroID(format string) string {
	if format == "sha256" {
		return strings.Repeat("0", 64)
	}
	return strings.Repeat("0", 40)
}

func BuildTree(ws *copyrecord.Workspace, format, base string, t0 map[string]TreeEntry, changes map[string]*TreeEntry) (string, error) {
	const index = "build-index"
	_ = os.Remove(ws.Path(index))
	if _, err := ws.GitIndex(index, nil, "read-tree", base); err != nil {
		return "", err
	}
	names := make([]string, 0, len(changes))
	for name := range changes {
		names = append(names, name)
	}
	sort.Strings(names)
	var info bytes.Buffer
	for _, name := range names {
		if c := changes[name]; c == nil {
			fmt.Fprintf(&info, "0 %s\t%s\x00", zeroID(format), name)
		} else {
			fmt.Fprintf(&info, "%s %s\t%s\x00", c.Mode, c.ID, name)
		}
	}
	if info.Len() > 0 {
		if _, err := ws.GitIndex(index, &info, "update-index", "-z", "--index-info"); err != nil {
			return "", err
		}
	}
	want := make(map[string]TreeEntry, len(t0)+len(changes))
	for name, e := range t0 {
		want[name] = e
	}
	for name, c := range changes {
		if c == nil {
			delete(want, name)
		} else {
			want[name] = *c
		}
	}
	staged, err := ws.GitIndex(index, nil, "ls-files", "-z", "--stage")
	if err != nil {
		return "", err
	}
	missing := make(map[string]bool, len(want))
	for name := range want {
		missing[name] = true
	}
	for _, rec := range strings.Split(string(staged), "\x00") {
		if rec == "" {
			continue
		}
		meta, name, ok := strings.Cut(rec, "\t")
		e, wanted := want[name]
		if !ok || !wanted || meta != e.Mode+" "+e.ID+" 0" {
			return "", fmt.Errorf("bubble: error: git staged %s, which bubble did not mean to stage; nothing was written", readout.Inline(strconv.Quote(name)))
		}
		delete(missing, name)
	}
	if len(missing) > 0 {
		first := slices.Min(slices.Collect(maps.Keys(missing)))
		return "", fmt.Errorf("bubble: error: git refused %d path(s), the first is %s. Nothing was written. Rename or remove it in the sandbox, then export again", len(missing), readout.Inline(strconv.Quote(first)))
	}
	out, err := ws.GitIndex(index, nil, "write-tree")
	if err != nil {
		return "", err
	}
	tree := strings.TrimSpace(string(out))
	if !isHexID(tree) {
		return "", fmt.Errorf("bubble: error: git write-tree gave no tree id")
	}
	return tree, nil
}

type IgnoreSource struct {
	ExcludesFile string
	Prefix       string
	Above        map[string][]byte
	Gitignores   map[string]string
}

type IgnoreLayoutError struct {
	Name string
}

func (e *IgnoreLayoutError) Error() string {
	return fmt.Sprintf("bubble: error: the .gitignore at %s has a path too long, or too oddly named, for bubble to lay out on the Mac, so it cannot tell which new files git ignores. Nothing was written. Shorten the path or remove that file in the sandbox, then export again", strconv.Quote(e.Name))
}

func cleanRelPath(name string) bool {
	if name == "" || strings.HasPrefix(name, "/") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func writeIgnoreFile(tree, name string, content []byte) error {
	if !IsGitignore(name) || !cleanRelPath(name) {
		return fmt.Errorf("bubble: error: unexpected .gitignore path %q", name)
	}
	p := filepath.Join(tree, filepath.FromSlash(name))
	err := os.MkdirAll(filepath.Dir(p), 0o700)
	var f *os.File
	if err == nil {
		f, err = os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	}
	if err != nil {
		if errors.Is(err, syscall.ENAMETOOLONG) || errors.Is(err, syscall.EEXIST) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.EISDIR) || errors.Is(err, syscall.EILSEQ) {
			return &IgnoreLayoutError{Name: name}
		}
		return fmt.Errorf("bubble: error: could not lay out %s for the ignore check: %w", readout.Inline(strconv.Quote(name)), err)
	}
	if _, err := f.Write(content); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func readBlobs(ws *copyrecord.Workspace, ids []string) (map[string][]byte, error) {
	blobs := make(map[string][]byte, len(ids))
	var stdin bytes.Buffer
	for _, id := range ids {
		if !isHexID(id) {
			return nil, fmt.Errorf("bubble: internal error: %q is not a blob id", id)
		}
		if _, dup := blobs[id]; dup {
			continue
		}
		blobs[id] = nil
		stdin.WriteString(id)
		stdin.WriteByte('\n')
	}
	if len(blobs) == 0 {
		return blobs, nil
	}
	out, err := ws.Git(&stdin, "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	bad := fmt.Errorf("bubble: error: git cat-file gave output bubble cannot read")
	for len(out) > 0 {
		line, rest, ok := bytes.Cut(out, []byte("\n"))
		fields := strings.Fields(string(line))
		if ok && len(fields) == 2 && fields[1] == "missing" {
			return nil, fmt.Errorf("bubble: error: the copy record lacks the blob %s", readout.Inline(fields[0]))
		}
		if !ok || len(fields) != 3 || fields[1] != "blob" {
			return nil, bad
		}
		size, err := strconv.Atoi(fields[2])
		if _, wanted := blobs[fields[0]]; !wanted || err != nil || size < 0 || len(rest) < size+1 || rest[size] != '\n' {
			return nil, bad
		}
		blobs[fields[0]] = rest[:size:size]
		out = rest[size+1:]
	}
	for id, data := range blobs {
		if data == nil {
			return nil, fmt.Errorf("bubble: error: the copy record lacks the blob %s", id)
		}
	}
	return blobs, nil
}

func layOutIgnoreTree(ws *copyrecord.Workspace, tree string, src IgnoreSource) error {
	if src.Prefix != "" && !cleanRelPath(src.Prefix) {
		return fmt.Errorf("bubble: error: the copy record holds a project folder path bubble cannot use: %q", src.Prefix)
	}
	above := make([]string, 0, len(src.Above))
	for dir := range src.Above {
		if src.Prefix == "" || (dir != "" && !strings.HasPrefix(src.Prefix, dir+"/")) {
			return fmt.Errorf("bubble: error: the copy record holds a .gitignore that is not above the project folder: %q", dir)
		}
		above = append(above, dir)
	}
	sort.Strings(above)
	for _, dir := range above {
		name := ".gitignore"
		if dir != "" {
			name = dir + "/.gitignore"
		}
		if err := writeIgnoreFile(tree, name, src.Above[dir]); err != nil {
			return err
		}
	}
	names := make([]string, 0, len(src.Gitignores))
	ids := make([]string, 0, len(src.Gitignores))
	byKey := map[string]string{}
	for name, id := range src.Gitignores {
		names = append(names, name)
		ids = append(ids, id)
	}
	sort.Strings(names)
	for _, name := range names {
		k := aliasKey(name)
		if other, clash := byKey[k]; clash {
			return &AliasError{A: other, B: name}
		}
		byKey[k] = name
	}
	blobs, err := readBlobs(ws, ids)
	if err != nil {
		return err
	}
	root := tree
	if src.Prefix != "" {
		root = filepath.Join(tree, filepath.FromSlash(src.Prefix))
		if err := os.MkdirAll(root, 0o700); err != nil {
			return fmt.Errorf("bubble: error: could not lay out the project folder for the ignore check: %w", err)
		}
	}
	for _, name := range names {
		if err := writeIgnoreFile(root, name, blobs[src.Gitignores[name]]); err != nil {
			return err
		}
	}
	return nil
}

func IgnoredPaths(ws *copyrecord.Workspace, src IgnoreSource, candidates []string) (map[string]bool, error) {
	ignored := map[string]bool{}
	if len(candidates) == 0 {
		return ignored, nil
	}
	if f, err := os.Open(src.ExcludesFile); err == nil {
		f.Close()
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("bubble: error: could not read the saved git ignore rules: %w", err)
	}
	_ = os.Remove(ws.Path(ignoreIndex))
	tree := ws.Path("ignore-tree")
	if err := os.RemoveAll(tree); err != nil {
		return nil, err
	}
	if err := os.Mkdir(tree, 0o700); err != nil {
		return nil, err
	}
	if err := layOutIgnoreTree(ws, tree, src); err != nil {
		return nil, err
	}
	verdicts, err := checkIgnore(ws, tree, src, candidates)
	if err != nil {
		return nil, err
	}
	exact := make(map[string]string, len(src.Gitignores))
	for name := range src.Gitignores {
		full := path.Join(src.Prefix, name)
		exact[aliasKey(full)] = full
	}
	folders := map[string]string{}
	for dir := range ParentDirs(maps.Keys(src.Gitignores)) {
		folders[aliasKey(dir)] = dir
	}
	root := ""
	if src.Prefix != "" {
		root = src.Prefix + "/"
	}
	twins := map[string]string{}
	for c, v := range verdicts {
		if own, ok := exact[aliasKey(v.source)]; ok && own != v.source {
			return nil, &AliasError{A: path.Dir(strings.TrimPrefix(own, root)), B: path.Dir(strings.TrimPrefix(v.source, root))}
		}
		if dir, ok := folders[aliasKey(c)]; ok && strings.HasSuffix(v.pattern, "/") {
			twins[c] = dir
		}
		if v.ignores() {
			ignored[c] = true
		}
	}
	return ignored, refuseTwins(ws, tree, src, twins)
}

func refuseTwins(ws *copyrecord.Workspace, tree string, src IgnoreSource, twins map[string]string) error {
	if len(twins) == 0 {
		return nil
	}
	parents := map[string]bool{}
	for c := range twins {
		if dir := path.Dir(c); dir != "." {
			parents[dir] = true
		}
	}
	verdicts, err := checkIgnore(ws, tree, src, slices.Sorted(maps.Keys(parents)))
	if err != nil {
		return err
	}
	for _, c := range slices.Sorted(maps.Keys(twins)) {
		if !verdicts[path.Dir(c)].ignores() {
			return &AliasError{A: twins[c], B: c}
		}
	}
	return nil
}

const (
	ignoreIndex    = "ignore-index"
	maxCheckedPath = 1000
)

type ignoreVerdict struct {
	source  string
	pattern string
}

func (v ignoreVerdict) ignores() bool {
	return v.pattern != "" && !strings.HasPrefix(v.pattern, "!")
}

func checkIgnore(ws *copyrecord.Workspace, tree string, src IgnoreSource, names []string) (map[string]ignoreVerdict, error) {
	verdicts := map[string]ignoreVerdict{}
	if len(names) == 0 {
		return verdicts, nil
	}
	var stdin bytes.Buffer
	sent := make(map[string][]string, len(names))
	var long []string
	oddNames := false
	for _, name := range names {
		full := name
		if src.Prefix != "" {
			full = src.Prefix + "/" + name
		}
		if strings.HasPrefix(full, ":") {
			full = "./" + full
		}
		if len(full) > maxCheckedPath {
			long = append(long, name)
			full = path.Dir(full[:maxCheckedPath])
		}
		oddNames = oddNames || strings.Contains(full, "\n")
		if _, asked := sent[full]; !asked {
			stdin.WriteString(full)
			stdin.WriteByte(0)
		}
		sent[full] = append(sent[full], name)
	}
	ctx, cancel := context.WithTimeout(context.Background(), importTimeout)
	defer cancel()
	cmd := ws.Command(ctx, ignoreIndex, "--work-tree="+tree, "-c", "core.bare=false", "-c", "core.excludesFile="+src.ExcludesFile, "check-ignore", "-v", "-z", "--stdin", "--no-index")
	cmd.Env = slices.DeleteFunc(cmd.Env, func(kv string) bool { return strings.HasPrefix(kv, "GIT_LITERAL_PATHSPECS=") })
	cmd.Stdin = &stdin
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return verdicts, refuseLongPaths(long, verdicts)
		}
		if oddNames {
			stderr.Reset()
		}
		return nil, gitFailure(ctx, "check-ignore", err, stderr.String())
	}
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if len(fields)%4 != 0 {
		return nil, fmt.Errorf("bubble: error: git check-ignore gave output bubble cannot read")
	}
	for ; len(fields) > 0; fields = fields[4:] {
		asked, ok := sent[fields[3]]
		if !ok {
			return nil, fmt.Errorf("bubble: error: git check-ignore named a path bubble did not ask about: %s", readout.Inline(strconv.Quote(fields[3])))
		}
		for _, name := range asked {
			verdicts[name] = ignoreVerdict{source: fields[0], pattern: fields[2]}
		}
	}
	return verdicts, refuseLongPaths(long, verdicts)
}

func refuseLongPaths(long []string, verdicts map[string]ignoreVerdict) error {
	for _, name := range long {
		if !verdicts[name].ignores() {
			return fmt.Errorf("bubble: error: the sandbox has a new file whose path is longer than %d bytes, too long for the Mac. It starts with %s. Nothing was written. Shorten or remove it in the sandbox, then export again", maxCheckedPath, strconv.Quote(name[:min(len(name), 80)]))
		}
	}
	return nil
}
