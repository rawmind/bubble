package vm

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/text/unicode/norm"

	"bubble/internal/config"
	"bubble/internal/readout"
)

const (
	copyRecordVersion   = 1
	copyRecordFile      = "record.json"
	copyRecordStoreDir  = "git"
	copyRecordFixedPath = "/usr/bin:/bin:/usr/sbin:/sbin"
	maxCopyChangeNames  = 5
)

type statStamp struct {
	ino   uint64
	size  int64
	mtime int64
	ctime int64
	mode  os.FileMode
}

type probeResult struct {
	visible  []visibleEntry
	stamps   map[string]statStamp
	root     statStamp
	vanished []string
}

type visibleEntry struct {
	kind  byte
	exec  bool
	size  int64
	mtime int64
	name  string
}

type snapshotFile struct {
	entry visibleEntry
	blob  string
}

type copyRecordMeta struct {
	Version      int      `json:"version"`
	Generation   int      `json:"generation"`
	Tree         string   `json:"tree"`
	ObjectFormat string   `json:"objectFormat"`
	Git          bool     `json:"git"`
	HostCommit   string   `json:"hostCommit,omitempty"`
	BubbleIgnore []string `json:"bubbleignore"`
	Time         string   `json:"time"`
}

type copyJob struct {
	vmName  string
	cfg     config.Config
	lock    workspaceLock
	source  string
	dest    string
	key     string
	matcher IgnoreMatcher
}

type copyChangedError struct{ names []string }

func (e *copyChangedError) Error() string {
	shown := e.names
	more := ""
	if len(shown) > maxCopyChangeNames {
		more = fmt.Sprintf(" and %d more", len(shown)-maxCopyChangeNames)
		shown = shown[:maxCopyChangeNames]
	}
	quoted := make([]string, len(shown))
	for i, n := range shown {
		quoted[i] = strconv.Quote(n)
	}
	return fmt.Sprintf("bubble: error: files on the host changed while bubble copied them, twice in a row: %s%s. Stop whatever is writing them and run the command again", strings.Join(quoted, ", "), more)
}

func copyRecordKey(addedName string) string {
	if addedName == "" {
		return "main"
	}
	return "repo-" + strings.TrimSuffix(config.PatchFileName(addedName), ".patch")
}

func copyRecordDir(cfg config.Config, key string) string {
	return filepath.Join(cfg.SandboxDir, "base", key)
}

var recordedCopy = runRecordedCopy

var listCopyForHints = func(lock workspaceLock, vmName string, cfg config.Config, dest string) ([]listEntry, error) {
	j, err := newJailSpec(vmName, cfg, dest)
	if err != nil {
		return nil, err
	}
	return listCopy(lock, j)
}

var copyRecordNow = time.Now

var copyStampClock = time.Now

var coarseStampMargin = 2 * time.Second

var coarseFileTimes = coarseTimestamps

var snapshotStep = buildSnapshot

const sentPrefix = "bubble-sent:"

func sentNames(out []byte) []string {
	var names []string
	for _, line := range strings.Split(string(out), "\n") {
		rest, ok := strings.CutPrefix(line, sentPrefix)
		if !ok || strings.HasSuffix(rest, "/") {
			continue
		}
		if name := strings.TrimPrefix(unescapeRsyncName(rest), "./"); name != "" {
			names = append(names, name)
		}
	}
	return names
}

func runRecordedCopy(job copyJob, push func() ([]string, error)) error {
	dir := copyRecordDir(job.cfg, job.key)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("bubble: error: could not create the copy record folder: %w", err)
	}
	clearRecordScratch(dir)
	host, err := listHostFiles(job.source)
	if err != nil {
		return err
	}
	infoExclude, err := hostInfoExclude(job.source)
	if err != nil {
		return err
	}
	coarse := coarseFileTimes(job.source)
	gen := nextCopyGeneration(dir)
	if err := removeCopyRecordMeta(dir); err != nil {
		return err
	}
	store, err := prepareSnapshotStore(dir, host.objectFormat)
	if err != nil {
		return err
	}
	defer store.close()
	if err := writeInfoExclude(store.gitDir, infoExclude); err != nil {
		return err
	}
	var probe probeResult
	var snap snapshotResult
	var start, pushed time.Time
	for attempt := 0; ; attempt++ {
		if attempt > 0 && coarse {
			waitPast(pushed.Add(coarseStampMargin))
		}
		start = copyStampClock()
		probe, err = probeCopy(job.source, store.tmp, job.matcher)
		if err != nil {
			return err
		}
		done := make(chan snapshotResult, 1)
		go func(p probeResult, h hostFiles) { done <- snapshotStep(store, h, job.source, p.visible) }(probe, host)
		sent, pushErr := push()
		snap = <-done
		pushed = copyStampClock()
		after, err := listHostFiles(job.source)
		if err != nil {
			return err
		}
		var changed []string
		if pushErr != nil {
			changed = mergeNames(listingDifference(host, after), missingPaths(job.source, probe, host))
			if len(changed) == 0 {
				return pushErr
			}
		} else {
			if snap.err != nil {
				return snap.err
			}
			changed = mergeNames(snap.changed, postCopyCheck(job.source, host, after, snap, probe, start, coarse))
			unexpected, err := sentOutsideProbe(job.source, sent, probe, after)
			if err != nil {
				return err
			}
			changed = mergeNames(mergeNames(changed, unexpected), unsentSnapshotFiles(snap, sent))
			if len(changed) == 0 {
				break
			}
		}
		if attempt == 1 {
			return &copyChangedError{names: changed}
		}
		fmt.Fprintf(workspaceNoticeWriter, "bubble: %d file(s) changed on the host during the copy; copying again...\n", len(changed))
		host = after
	}
	hints, err := listCopyForHints(job.lock, job.vmName, job.cfg, job.dest)
	if err != nil {
		fmt.Fprintf(workspaceNoticeWriter, "bubble: note: could not read the change times of the copy (%s); the next export reads every file again\n", readout.Inline(err.Error()))
		hints = nil
	}
	return writeCopyRecord(dir, gen, job.matcher, host, probe.visible, snap, hints)
}

func waitPast(t time.Time) {
	if d := time.Until(t); d > 0 {
		time.Sleep(d)
	}
}

func clearRecordScratch(dir string) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") && strings.Contains(e.Name(), ".tmp-") {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func nextCopyGeneration(dir string) int {
	highest := 0
	if m, err := readCopyRecordMeta(dir); err == nil {
		highest = m.Generation
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		parts := strings.Split(e.Name(), ".")
		if len(parts) != 3 || parts[2] != "z" {
			continue
		}
		if n, err := strconv.Atoi(parts[1]); err == nil && n > highest {
			highest = n
		}
	}
	return highest + 1
}

func mergeNames(a, b []string) []string {
	seen := make(map[string]struct{}, len(a)+len(b))
	var out []string
	for _, list := range [][]string{a, b} {
		for _, n := range list {
			if _, ok := seen[n]; ok {
				continue
			}
			seen[n] = struct{}{}
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

var runRsyncList = func(args ...string) ([]byte, []byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	cmd := boundedCommand(ctx, "rsync", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), explainTimeout(ctx, defaultSubprocessTimeout, err)
}

func unescapeRsyncName(name string) string {
	if !strings.Contains(name, "\\#") {
		return name
	}
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		if name[i] == '\\' && i+4 < len(name) && name[i+1] == '#' && isOctal(name[i+2]) && isOctal(name[i+3]) && isOctal(name[i+4]) {
			b.WriteByte((name[i+2]-'0')<<6 | (name[i+3]-'0')<<3 | (name[i+4] - '0'))
			i += 4
			continue
		}
		b.WriteByte(name[i])
	}
	return b.String()
}

func isOctal(c byte) bool {
	return c >= '0' && c <= '7'
}

func probeCopy(dir, scratch string, matcher IgnoreMatcher) (probeResult, error) {
	fail := func(detail string) (probeResult, error) {
		return probeResult{}, fmt.Errorf("bubble: error: could not work out which files the copy of %s takes: %s", readout.Inline(dir), readout.Inline(detail))
	}
	rootInfo, err := os.Lstat(dir)
	if err != nil {
		return fail(err.Error())
	}
	empty, err := os.MkdirTemp(scratch, "probe-")
	if err != nil {
		return fail(err.Error())
	}
	defer os.RemoveAll(empty)
	args := append([]string{"-a", "-n", "--out-format=%n"}, matcher.toRsyncArgs()...)
	out, stderr, err := runRsyncList(append(args, dir+"/", empty+"/")...)
	if err != nil && !onlyVanishedFiles(stderr, err) {
		detail := strings.TrimSpace(lastLine(string(stderr)))
		if detail == "" {
			detail = err.Error()
		}
		return fail(detail)
	}
	res := probeResult{stamps: map[string]statStamp{}, root: stampOf(rootInfo)}
	for _, line := range strings.Split(string(out), "\n") {
		name := strings.TrimSuffix(unescapeRsyncName(line), "/")
		name = strings.TrimPrefix(name, "./")
		if name == "" || name == "." {
			continue
		}
		if name == ".git" || strings.HasPrefix(name, ".git/") {
			continue
		}
		if err := validateProbeName(name); err != nil {
			return probeResult{}, err
		}
		if _, dup := res.stamps[name]; dup {
			continue
		}
		e, st, err := lstatEntry(dir, name)
		if errors.Is(err, os.ErrNotExist) {
			res.vanished = append(res.vanished, name)
			continue
		}
		if err != nil {
			return probeResult{}, fmt.Errorf("bubble: error: could not read %q on the host while bubble listed the copy: %v", name, err)
		}
		res.stamps[name] = st
		res.visible = append(res.visible, e)
	}
	sort.Slice(res.visible, func(i, k int) bool { return res.visible[i].name < res.visible[k].name })
	return res, nil
}

func validateProbeName(name string) error {
	if strings.HasPrefix(name, "/") {
		return fmt.Errorf("bubble: error: rsync listed an absolute path for the copy: %q", name)
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || part == "." || part == ".." {
			return fmt.Errorf("bubble: error: rsync listed a path with an empty, . or .. part for the copy: %q", name)
		}
	}
	return nil
}

func statVisible(dir, name string) (visibleEntry, error) {
	e, _, err := lstatEntry(dir, name)
	return e, err
}

func lstatEntry(dir, name string) (visibleEntry, statStamp, error) {
	info, err := os.Lstat(filepath.Join(dir, name))
	if err != nil {
		return visibleEntry{}, statStamp{}, err
	}
	e := visibleEntry{name: name, size: info.Size(), mtime: info.ModTime().Unix()}
	switch m := info.Mode(); {
	case m.IsRegular():
		e.kind = 'f'
		e.exec = m.Perm()&0o100 != 0
	case m.IsDir():
		e.kind = 'd'
		e.size = 0
	case m&os.ModeSymlink != 0:
		e.kind = 'l'
	default:
		e.kind = 'o'
		e.size = 0
	}
	return e, stampOf(info), nil
}

func (s statStamp) touchedSince(t time.Time) bool {
	n := t.UnixNano()
	return s.mtime >= n || s.ctime >= n
}

func postCopyCheck(dir string, before, after hostFiles, snap snapshotResult, probe probeResult, start time.Time, coarse bool) []string {
	var changed []string
	for _, f := range snap.files {
		name := f.entry.name
		_, st, err := lstatEntry(dir, name)
		if err != nil || st != probe.stamps[name] || (coarse && st.touchedSince(start.Add(-coarseStampMargin))) {
			changed = append(changed, name)
		}
	}
	for _, name := range probe.vanished {
		if before.lists(name) {
			changed = append(changed, name)
		}
	}
	changed = append(changed, listingDifference(before, after)...)
	return changed
}

func unsentSnapshotFiles(snap snapshotResult, sent []string) []string {
	got := make(map[string]struct{}, len(sent))
	for _, name := range sent {
		got[name] = struct{}{}
	}
	var out []string
	for _, f := range snap.files {
		if f.entry.kind != 'f' {
			continue
		}
		if _, ok := got[f.entry.name]; !ok {
			out = append(out, f.entry.name)
		}
	}
	return out
}

func onlyVanishedFiles(output []byte, err error) bool {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || (exitErr.ExitCode() != 23 && exitErr.ExitCode() != 24) {
		return false
	}
	found := false
	for _, line := range strings.Split(string(output), "\n") {
		if !strings.Contains(line, "error:") && !strings.Contains(line, "warning:") {
			continue
		}
		if !strings.HasSuffix(strings.TrimSpace(line), "No such file or directory") {
			return false
		}
		found = true
	}
	return found
}

func sentOutsideProbe(dir string, sent []string, probe probeResult, host hostFiles) ([]string, error) {
	known := map[string]struct{}{}
	for _, e := range probe.visible {
		known[e.name] = struct{}{}
		known[norm.NFC.String(e.name)] = struct{}{}
	}
	nested := nestedRepos(probe.visible, host.gitlinks)
	var unknown []string
	for _, name := range sent {
		if _, ok := known[name]; ok {
			continue
		}
		if _, ok := known[norm.NFC.String(name)]; ok {
			continue
		}
		if underAny(name, nested) || hasGitPart(name) {
			continue
		}
		unknown = append(unknown, name)
	}
	if len(unknown) == 0 || !host.git {
		return unknown, nil
	}
	ignored, err := gitIgnoredNames(dir, unknown)
	if err != nil {
		return unknown, nil
	}
	if len(ignored) == 0 {
		return unknown, nil
	}
	var out []string
	for _, name := range unknown {
		if _, ok := ignored[name]; !ok {
			out = append(out, name)
		}
	}
	return out, nil
}

func gitIgnoredNames(dir string, names []string) (map[string]struct{}, error) {
	out, err := runHostRepoGitInput(dir, bytes.NewReader(encodeNames(names)), "check-ignore", "-z", "--stdin")
	var exitErr *exec.ExitError
	if err != nil && !(errors.As(err, &exitErr) && exitErr.ExitCode() == 1) {
		return nil, err
	}
	ignored := map[string]struct{}{}
	for _, name := range strings.Split(string(out), "\x00") {
		if name != "" {
			ignored[name] = struct{}{}
		}
	}
	return ignored, nil
}

func missingPaths(dir string, probe probeResult, host hostFiles) []string {
	var out []string
	for _, e := range probe.visible {
		if !host.lists(e.name) {
			continue
		}
		if _, err := os.Lstat(filepath.Join(dir, e.name)); errors.Is(err, os.ErrNotExist) {
			out = append(out, e.name)
		}
	}
	return out
}

func listingDifference(before, after hostFiles) []string {
	if before.git != after.git {
		return []string{"."}
	}
	var out []string
	for name := range before.files {
		if _, ok := after.files[name]; !ok {
			out = append(out, name)
		}
	}
	for name := range after.files {
		if _, ok := before.files[name]; !ok {
			out = append(out, name)
		}
	}
	if strings.Join(before.gitlinks, "\x00") != strings.Join(after.gitlinks, "\x00") {
		out = append(out, before.gitlinks...)
		out = append(out, after.gitlinks...)
	}
	return out
}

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
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	full := append(append([]string{"-C", dir}, hostRepoGitConfig...), args...)
	cmd := boundedCommand(ctx, "git", full...)
	cmd.Env = hostRepoGitEnv()
	cmd.Stdin = stdin
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err = explainTimeout(ctx, defaultSubprocessTimeout, err); err != nil {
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

type hostFiles struct {
	git          bool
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

type snapshotResult struct {
	source  string
	host    hostFiles
	nested  []string
	files   []snapshotFile
	tree    string
	changed []string
	err     error
}

func buildSnapshot(store *snapshotStore, host hostFiles, source string, visible []visibleEntry) snapshotResult {
	res := snapshotResult{source: source, host: host, nested: nestedRepos(visible, host.gitlinks)}
	paths := snapshotPaths(visible, host, res.nested)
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
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	cmd := s.command(ctx, withGitDir, args...)
	cmd.Stdin = stdin
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err = explainTimeout(ctx, defaultSubprocessTimeout, err); err != nil {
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
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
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
	waitErr := explainTimeout(ctx, defaultSubprocessTimeout, cmd.Wait())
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

func readCopyRecordMeta(dir string) (copyRecordMeta, error) {
	data, err := os.ReadFile(filepath.Join(dir, copyRecordFile))
	if err != nil {
		return copyRecordMeta{}, err
	}
	var m copyRecordMeta
	if err := json.Unmarshal(data, &m); err != nil {
		return copyRecordMeta{}, err
	}
	if m.Version != copyRecordVersion {
		return copyRecordMeta{}, fmt.Errorf("copy record version %d", m.Version)
	}
	return m, nil
}

func removeCopyRecordMeta(dir string) error {
	if err := os.Remove(filepath.Join(dir, copyRecordFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("bubble: error: could not remove the old copy record: %w", err)
	}
	return nil
}

func encodeVisible(visible []visibleEntry) []byte {
	var b bytes.Buffer
	for _, e := range visible {
		exec := 0
		if e.exec {
			exec = 1
		}
		fmt.Fprintf(&b, "%c %d %d %d %s\x00", e.kind, exec, e.size, e.mtime, e.name)
	}
	return b.Bytes()
}

func encodeNames(names []string) []byte {
	var b bytes.Buffer
	for _, n := range names {
		b.WriteString(n)
		b.WriteByte(0)
	}
	return b.Bytes()
}

func encodeHints(visible []visibleEntry, hints []listEntry) []byte {
	byName := make(map[string]fileTime, len(hints))
	for _, h := range hints {
		byName[h.name] = h.ctime
	}
	var b bytes.Buffer
	for _, e := range visible {
		if t, ok := byName[e.name]; ok {
			fmt.Fprintf(&b, "%d.%09d %s\x00", t.sec, t.nsec, e.name)
		}
	}
	return b.Bytes()
}

func zlibBytes(data []byte) []byte {
	var b bytes.Buffer
	zw := zlib.NewWriter(&b)
	_, _ = zw.Write(data)
	_ = zw.Close()
	return b.Bytes()
}

func readZlibFile(p string) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	zr, err := zlib.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	return io.ReadAll(zr)
}

func hostGlobalExcludes(source string) ([]byte, error) {
	if out, err := runHostRepoGit(source, "config", "--path", "--get", "core.excludesFile"); err == nil {
		if p := strings.TrimSpace(string(out)); p != "" {
			if !filepath.IsAbs(p) {
				p = filepath.Join(source, p)
			}
			return readOptionalFile(p)
		}
	}
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, nil
		}
		base = filepath.Join(home, ".config")
	}
	return readOptionalFile(filepath.Join(base, "git", "ignore"))
}

func writeCopyRecord(dir string, gen int, matcher IgnoreMatcher, host hostFiles, visible []visibleEntry, snap snapshotResult, hints []listEntry) error {
	excludes := host.excludes
	files := map[string][]byte{
		fmt.Sprintf("visible.%d.z", gen): zlibBytes(encodeVisible(visible)),
		fmt.Sprintf("nested.%d.z", gen):  zlibBytes(encodeNames(snap.nested)),
		fmt.Sprintf("ctime.%d.z", gen):   zlibBytes(encodeHints(visible, hints)),
		"excludes":                       excludes,
	}
	for name, data := range files {
		if err := writeFileAtomic(filepath.Join(dir, name), data); err != nil {
			return fmt.Errorf("bubble: error: could not write the copy record: %w", err)
		}
	}
	meta := copyRecordMeta{
		Version:      copyRecordVersion,
		Generation:   gen,
		Tree:         snap.tree,
		ObjectFormat: host.objectFormat,
		Git:          host.git,
		HostCommit:   host.commit,
		BubbleIgnore: matcher.rulesInOrder(),
		Time:         copyRecordNow().UTC().Format(time.RFC3339Nano),
	}
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(dir, copyRecordFile), append(data, '\n')); err != nil {
		return fmt.Errorf("bubble: error: could not write the copy record: %w", err)
	}
	removeOtherGenerations(dir, gen)
	return nil
}

func removeOtherGenerations(dir string, keep int) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	suffix := "." + strconv.Itoa(keep) + ".z"
	for _, e := range entries {
		n := e.Name()
		if !strings.HasSuffix(n, ".z") || strings.HasSuffix(n, suffix) {
			continue
		}
		for _, prefix := range []string{"visible.", "nested.", "ctime.", "stat."} {
			if strings.HasPrefix(n, prefix) {
				_ = os.Remove(filepath.Join(dir, n))
			}
		}
	}
}

func writeFileAtomic(p string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(p), "."+filepath.Base(p)+".tmp-")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Chmod(name, 0o600); err != nil {
		os.Remove(name)
		return err
	}
	return os.Rename(name, p)
}
