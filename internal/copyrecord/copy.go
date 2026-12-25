package copyrecord

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"

	"bubble/internal/readout"
)

const (
	copyRecordVersion   = 3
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
	Version      int               `json:"version"`
	Tree         string            `json:"tree"`
	ObjectFormat string            `json:"objectFormat"`
	Git          bool              `json:"git"`
	HostCommit   string            `json:"hostCommit,omitempty"`
	BubbleIgnore []string          `json:"bubbleignore"`
	Time         string            `json:"time"`
	Prefix       string            `json:"prefix,omitempty"`
	Above        map[string][]byte `json:"gitignoresAbove,omitempty"`
}

type Job struct {
	Source      string
	Dir         string
	Filters     []string
	IgnoreRules []string
	Notices     io.Writer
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

var copyRecordNow = time.Now

var copyStampClock = time.Now

var coarseStampMargin = 2 * time.Second

var coarseFileTimes = coarseTimestamps

var snapshotStep = buildSnapshot

const sentPrefix = "bubble-sent:"

func PushFlags() []string {
	return []string{"--ignore-times", "--out-format=" + sentPrefix + "%n"}
}

func PushResult(output []byte, err error) ([]string, error) {
	if err != nil && !onlyVanishedFiles(output, err) {
		return nil, err
	}
	return sentNames(output), nil
}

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

func Run(job Job, push func() ([]string, error)) error {
	dir := job.Dir
	if job.Notices == nil {
		job.Notices = io.Discard
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("bubble: error: could not create the copy record folder: %w", err)
	}
	clearRecordScratch(dir)
	host, err := listHostFiles(job.Source)
	if err != nil {
		return err
	}
	infoExclude, err := hostInfoExclude(job.Source)
	if err != nil {
		return err
	}
	coarse := coarseFileTimes(job.Source)
	if err := removeCopyRecordMeta(dir); err != nil {
		return err
	}
	clearExportState(dir, job.Notices)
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
		probe, err = probeCopy(job.Source, store.tmp, job.Filters)
		if err != nil {
			return err
		}
		done := make(chan snapshotResult, 1)
		go func(p probeResult, h hostFiles) { done <- snapshotStep(store, h, job.Source, p.visible) }(probe, host)
		sent, pushErr := push()
		snap = <-done
		pushed = copyStampClock()
		after, err := listHostFiles(job.Source)
		if err != nil {
			return err
		}
		var changed []string
		if pushErr != nil {
			changed = mergeNames(listingDifference(host, after), missingPaths(job.Source, probe, host))
			if len(changed) == 0 {
				return pushErr
			}
		} else {
			if snap.err != nil {
				return snap.err
			}
			changed = mergeNames(snap.changed, postCopyCheck(job.Source, host, after, snap, probe, start, coarse))
			unexpected, err := sentOutsideProbe(job.Source, sent, probe, after)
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
		fmt.Fprintf(job.Notices, "bubble: %d file(s) changed on the host during the copy; copying again...\n", len(changed))
		host = after
	}
	return writeCopyRecord(dir, job.IgnoreRules, host, snap, probe)
}

func waitPast(t time.Time) {
	if d := time.Until(t); d > 0 {
		time.Sleep(d)
	}
}

func clearRecordScratch(dir string) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if (strings.HasPrefix(e.Name(), ".") && strings.Contains(e.Name(), ".tmp-")) || strings.HasSuffix(e.Name(), ".z") {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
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
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	cmd := boundedCommand(ctx, "rsync", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), explainTimeout(ctx, commandTimeout, err)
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

func probeCopy(dir, scratch string, filters []string) (probeResult, error) {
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
	args := append([]string{"-a", "-n", "--out-format=%n"}, filters...)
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
		if exitErr.ExitCode() == 24 && (strings.HasPrefix(line, "file has vanished: ") || strings.HasPrefix(line, "rsync warning: some files vanished before they could be transferred")) {
			found = true
			continue
		}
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
	sent := make([]string, len(names))
	for i, name := range names {
		sent[i] = name
		if strings.HasPrefix(name, ":") {
			sent[i] = "./" + name
		}
	}
	out, err := runHostRepoGitInput(dir, bytes.NewReader(encodeNames(sent)), "check-ignore", "-z", "--stdin")
	var exitErr *exec.ExitError
	if err != nil && !(errors.As(err, &exitErr) && exitErr.ExitCode() == 1) {
		return nil, err
	}
	ignored := map[string]struct{}{}
	for _, name := range strings.Split(string(out), "\x00") {
		if strings.HasPrefix(name, "./:") {
			name = name[2:]
		}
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
