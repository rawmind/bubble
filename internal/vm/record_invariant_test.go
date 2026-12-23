package vm

import (
	"errors"
	"fmt"
	"io/fs"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/text/unicode/norm"
)

func gitListedInCopy(t *testing.T, dest string) map[string]struct{} {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(dest, ".git")); err != nil {
		return nil
	}
	cmd := exec.Command("git", "-C", dest, "-c", "core.precomposeUnicode=false", "-c", "core.fsmonitor=false", "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	listed := map[string]struct{}{}
	for _, n := range strings.Split(string(out), "\x00") {
		if n != "" {
			listed[oracleKey(dest, strings.TrimSuffix(n, "/"))] = struct{}{}
		}
	}
	return listed
}

func oracleKey(dest, name string) string {
	out, _ := exec.Command("git", "-C", dest, "config", "--type=bool", "core.ignorecase").Output()
	if strings.TrimSpace(string(out)) == "true" {
		return strings.ToLower(norm.NFC.String(name))
	}
	return norm.NFC.String(name)
}

func (h *recordHarness) requireRecordMatchesCopy(key string) {
	t := h.t
	t.Helper()
	listed := gitListedInCopy(t, h.dest)
	want := map[string]string{}
	wantStat := map[string]visibleEntry{}
	err := filepath.WalkDir(h.dest, func(p string, d fs.DirEntry, err error) error {
		require.NoError(t, err)
		rel, _ := filepath.Rel(h.dest, p)
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			if rel == ".git" {
				return filepath.SkipDir
			}
			if _, err := os.Lstat(filepath.Join(p, ".git")); err == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if _, ok := listed[oracleKey(h.dest, rel)]; listed != nil && !ok {
			return nil
		}
		e, err := statVisible(h.dest, rel)
		require.NoError(t, err)
		wantStat[rel] = e
		switch e.kind {
		case 'l':
			target, err := os.Readlink(p)
			require.NoError(t, err)
			want[rel] = "120000 " + target
		case 'f':
			data, err := os.ReadFile(p)
			require.NoError(t, err)
			want[rel] = snapshotMode(e) + " " + string(data)
		}
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, want, h.tree(key), "the snapshot holds exactly the files git lists in the copy, with the copy's content")

	visible := map[string]string{}
	for _, rec := range h.visible(key) {
		f := strings.SplitN(rec, " ", 5)
		visible[f[4]] = rec
	}
	for name, e := range wantStat {
		got, ok := visible[name]
		require.True(t, ok, "%q is in the copy and listed by git, so it is in the visible list", name)
		require.Equal(t, strings.TrimSuffix(string(encodeVisible([]visibleEntry{e})), "\x00"), got, "the visible list describes %q as the copy has it", name)
	}
}

type hostEdit struct {
	name string
	do   func(t *testing.T, dir string, n int)
}

func racingEdits() []hostEdit {
	return []hostEdit{
		{"nothing", func(*testing.T, string, int) {}},
		{"same-size rewrite keeping mtime", func(t *testing.T, dir string, n int) {
			p := filepath.Join(dir, "tracked.txt")
			info, err := os.Lstat(p)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(p, []byte(fmt.Sprintf("v%03d", n%1000)), 0o644))
			require.NoError(t, os.Chtimes(p, info.ModTime(), info.ModTime()))
		}},
		{"new file in a folder", func(t *testing.T, dir string, n int) {
			writeTestFile(t, dir, fmt.Sprintf("sub/new%d.txt", n), "n", 0o644)
		}},
		{"new file at the top", func(t *testing.T, dir string, n int) {
			writeTestFile(t, dir, fmt.Sprintf("top%d.txt", n), "n", 0o644)
		}},
		{"new file kept by a negated rule", func(t *testing.T, dir string, n int) {
			writeTestFile(t, dir, fmt.Sprintf("logs/keep%d.txt", n), "k", 0o644)
		}},
		{"remove a listed file", func(t *testing.T, dir string, n int) {
			_ = os.Remove(filepath.Join(dir, "sub", "victim.txt"))
		}},
		{"restore a listed file", func(t *testing.T, dir string, n int) {
			writeTestFile(t, dir, "sub/victim.txt", fmt.Sprintf("victim %d", n), 0o644)
		}},
		{"ignored churn in an ignored folder", func(t *testing.T, dir string, n int) {
			writeTestFile(t, dir, "node_modules/cache.bin", strings.Repeat("c", n%50+1), 0o644)
		}},
		{"ignored file in a listed folder", func(t *testing.T, dir string, n int) {
			writeTestFile(t, dir, fmt.Sprintf("sub/build%d.log", n), "l", 0o644)
		}},
		{"ignored file at the top", func(t *testing.T, dir string, n int) {
			writeTestFile(t, dir, ".DS_Store", strings.Repeat("d", n%7+1), 0o644)
		}},
		{"ignored log under a negated folder", func(t *testing.T, dir string, n int) {
			writeTestFile(t, dir, fmt.Sprintf("logs/run%d.log", n), "r", 0o644)
		}},
		{"change the executable bit", func(t *testing.T, dir string, n int) {
			mode := os.FileMode(0o644)
			if n%2 == 0 {
				mode = 0o755
			}
			require.NoError(t, os.Chmod(filepath.Join(dir, "run.sh"), mode))
		}},
		{"retarget a symlink", func(t *testing.T, dir string, n int) {
			p := filepath.Join(dir, "link")
			_ = os.Remove(p)
			require.NoError(t, os.Symlink(fmt.Sprintf("target%d", n%3), p))
		}},
	}
}

func newRacingRepo(t *testing.T) string {
	t.Helper()
	dir := newHostRepo(t)
	writeTestFile(t, dir, ".gitignore", "node_modules/\n*.log\n.DS_Store\nlogs/*\n!logs/keep*.txt\n", 0o644)
	writeTestFile(t, dir, "tracked.txt", "v000", 0o644)
	writeTestFile(t, dir, "run.sh", "#!/bin/sh\n", 0o755)
	writeTestFile(t, dir, "sub/victim.txt", "victim", 0o644)
	writeTestFile(t, dir, "node_modules/pkg/index.js", "x", 0o644)
	writeTestFile(t, dir, "logs/placeholder.log", "p", 0o644)
	require.NoError(t, os.Symlink("target0", filepath.Join(dir, "link")))
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-qm", "base")
	return dir
}

func TestRecordMatchesTheCopyWhileTheHostChanges(t *testing.T) {
	t.Run("git repo", func(t *testing.T) { raceCopies(t, newRacingRepo(t), 40) })
	t.Run("plain folder", func(t *testing.T) {
		dir := newRacingRepo(t)
		require.NoError(t, os.RemoveAll(filepath.Join(dir, ".git")))
		raceCopies(t, dir, 40)
	})
}

func raceCopies(t *testing.T, dir string, rounds int) {
	seed := time.Now().UnixNano()
	if v := os.Getenv("BUBBLE_RACE_SEED"); v != "" {
		parsed, err := strconv.ParseInt(v, 10, 64)
		require.NoError(t, err)
		seed = parsed
	}
	t.Logf("seed %d (set BUBBLE_RACE_SEED to replay)", seed)
	rng := rand.New(rand.NewSource(seed))
	h := newRecordHarness(t, dir)
	edits := racingEdits()
	pick := func() hostEdit {
		if rng.Intn(2) == 0 {
			return edits[0]
		}
		return edits[rng.Intn(len(edits))]
	}
	var log []string
	h.onPush = func(n int) {
		e := pick()
		log = append(log, fmt.Sprintf("push %d: %s", n, e.name))
		e.do(t, dir, n)
	}
	h.after = func(n int) {
		e := pick()
		log = append(log, fmt.Sprintf("after push %d: %s", n, e.name))
		e.do(t, dir, n+1000)
	}
	ok := 0
	for i := 0; i < rounds; i++ {
		log = log[:0]
		err := h.copy("main")
		var changed *copyChangedError
		if errors.As(err, &changed) {
			continue
		}
		require.NoError(t, err, "%v", log)
		ok++
		h.requireRecordMatchesCopy("main")
	}
	t.Logf("%d of %d copies succeeded", ok, rounds)
	require.GreaterOrEqual(t, ok, rounds/10, "copies still succeed while the host keeps changing")
}

func TestRecordMatchesTheCopyForEachEditAlone(t *testing.T) {
	for _, e := range racingEdits() {
		for _, when := range []string{"during the push", "after the push"} {
			t.Run(e.name+" "+when, func(t *testing.T) {
				dir := newRacingRepo(t)
				h := newRecordHarness(t, dir)
				hook := func(n int) {
					if n == 1 {
						e.do(t, dir, 7)
					}
				}
				if when == "during the push" {
					h.onPush = hook
				} else {
					h.after = hook
				}
				require.NoError(t, h.copy("main"))
				h.requireRecordMatchesCopy("main")
			})
		}
	}
}

func TestRecordMatchesTheCopyForEachEditAloneInAPlainFolder(t *testing.T) {
	for _, e := range racingEdits() {
		t.Run(e.name, func(t *testing.T) {
			dir := newRacingRepo(t)
			require.NoError(t, os.RemoveAll(filepath.Join(dir, ".git")))
			h := newRecordHarness(t, dir)
			h.onPush = func(n int) {
				if n == 1 {
					e.do(t, dir, 7)
				}
			}
			require.NoError(t, h.copy("main"))
			h.requireRecordMatchesCopy("main")
		})
	}
}

func TestRecordMatchesTheCopyAcrossResyncs(t *testing.T) {
	dir := newRacingRepo(t)
	h := newRecordHarness(t, dir)
	for i, e := range racingEdits() {
		e.do(t, dir, i)
		require.NoError(t, h.copy("main"), e.name)
		h.requireRecordMatchesCopy("main")
	}
}

func TestRecordedCopyNoticesARestoredTrackedFile(t *testing.T) {
	dir := newRacingRepo(t)
	require.NoError(t, os.Remove(filepath.Join(dir, "sub", "victim.txt")))
	h := newRecordHarness(t, dir)
	h.onPush = func(n int) {
		if n == 1 {
			writeTestFile(t, dir, "sub/victim.txt", "back", 0o644)
		}
	}
	require.NoError(t, h.copy("main"))
	require.Equal(t, 2, h.pushes, "a tracked file restored during the push is a change")
	h.requireRecordMatchesCopy("main")
}

func TestRecordedCopyNoticesAFileThatCameAndWentDuringThePush(t *testing.T) {
	for _, plain := range []bool{false, true} {
		t.Run(fmt.Sprintf("plain=%v", plain), func(t *testing.T) {
			dir := newRacingRepo(t)
			if plain {
				require.NoError(t, os.RemoveAll(filepath.Join(dir, ".git")))
			}
			h := newRecordHarness(t, dir)
			h.onPush = func(n int) {
				if n == 1 {
					writeTestFile(t, dir, "sub/ghost.txt", "boo", 0o644)
				}
			}
			h.after = func(n int) {
				if n == 1 {
					require.NoError(t, os.Remove(filepath.Join(dir, "sub", "ghost.txt")))
				}
			}
			require.NoError(t, h.copy("main"))
			require.Equal(t, 2, h.pushes, "the copy received a file the probe never saw")
			require.NoFileExists(t, filepath.Join(h.dest, "sub", "ghost.txt"))
			h.requireRecordMatchesCopy("main")
		})
	}
}

func TestRecordedCopyAcceptsAnIgnoredFileThatCameAndWent(t *testing.T) {
	dir := newRacingRepo(t)
	h := newRecordHarness(t, dir)
	h.onPush = func(n int) {
		if n == 1 {
			writeTestFile(t, dir, "sub/tmp.log", "x", 0o644)
		}
	}
	h.after = func(n int) {
		if n == 1 {
			require.NoError(t, os.Remove(filepath.Join(dir, "sub", "tmp.log")))
		}
	}
	require.NoError(t, h.copy("main"))
	require.Equal(t, 1, h.pushes, "git ignores it, so it is not a change")
}

func TestRecordedCopyOnACoarseFileSystemWaitsBeforeTheRetry(t *testing.T) {
	orig := coarseFileTimes
	t.Cleanup(func() { coarseFileTimes = orig })
	coarseFileTimes = func(string) bool { return true }
	dir := newRacingRepo(t)
	h := newRecordHarness(t, dir)
	time.Sleep(coarseStampMargin)
	h.onPush = func(n int) {
		if n == 1 {
			writeTestFile(t, dir, "tracked.txt", "v999", 0o644)
		}
	}
	start := time.Now()
	require.NoError(t, h.copy("main"))
	require.Equal(t, 2, h.pushes)
	require.GreaterOrEqual(t, time.Since(start), coarseStampMargin, "the retry starts only once the edit is older than the margin")
	h.requireRecordMatchesCopy("main")
}

func TestRecordAfterACaseOnlyRename(t *testing.T) {
	dir := newRacingRepo(t)
	gitIn(t, dir, "config", "core.ignorecase", "true")
	writeTestFile(t, dir, "Src/a.go", "package a\n", 0o644)
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-qm", "v")
	require.NoError(t, os.Rename(filepath.Join(dir, "Src"), filepath.Join(dir, "tmpx")))
	require.NoError(t, os.Rename(filepath.Join(dir, "tmpx"), filepath.Join(dir, "src")))
	h := newRecordHarness(t, dir)
	require.NoError(t, h.copy("main"))
	require.Contains(t, h.tree("main"), "src/a.go", "the snapshot holds the file under its name on disk")
	h.requireRecordMatchesCopy("main")
}

func TestRecordAfterSwappingTwoFolders(t *testing.T) {
	dir := newRacingRepo(t)
	writeTestFile(t, dir, "v1/conf", "version=1.0.1\n", 0o644)
	writeTestFile(t, dir, "v2/conf", "version=1.0.2\n", 0o644)
	when := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(filepath.Join(dir, "v1/conf"), when, when))
	require.NoError(t, os.Chtimes(filepath.Join(dir, "v2/conf"), when, when))
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-qm", "v")
	h := newRecordHarness(t, dir)
	require.NoError(t, h.copy("main"))
	require.NoError(t, os.Rename(filepath.Join(dir, "v1"), filepath.Join(dir, "old")))
	require.NoError(t, os.Rename(filepath.Join(dir, "v2"), filepath.Join(dir, "v1")))
	require.NoError(t, os.Rename(filepath.Join(dir, "old"), filepath.Join(dir, "v2")))
	require.NoError(t, h.copy("main"))
	h.requireRecordMatchesCopy("main")
}

func TestRecordAfterAFileMovedAwayAndBack(t *testing.T) {
	dir := newRacingRepo(t)
	h := newRecordHarness(t, dir)
	require.NoError(t, h.copy("main"))
	park := filepath.Join(filepath.Dir(dir), "parked-victim")
	require.NoError(t, os.Rename(filepath.Join(dir, "sub/victim.txt"), park))
	h.onPush = func(n int) {
		if n == 2 {
			require.NoError(t, os.Rename(park, filepath.Join(dir, "sub/victim.txt")))
		}
	}
	require.NoError(t, h.copy("main"))
	require.Equal(t, 3, h.pushes, "the file came back during the push, so bubble copies again")
	h.requireRecordMatchesCopy("main")
}

func TestRecordAfterTheSandboxChangesAFileButKeepsItsTimes(t *testing.T) {
	dir := newRacingRepo(t)
	h := newRecordHarness(t, dir)
	require.NoError(t, h.copy("main"))
	p := filepath.Join(h.dest, "tracked.txt")
	info, err := os.Lstat(p)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(p, []byte("EVIL"), 0o644))
	require.NoError(t, os.Chtimes(p, info.ModTime(), info.ModTime()))
	require.NoError(t, h.copy("main"))
	h.requireRecordMatchesCopy("main")
}

func TestRecordAfterAnEditToAFileWhoseNameStartsWithAHash(t *testing.T) {
	dir := newRacingRepo(t)
	writeTestFile(t, dir, "#notes", "aaaa", 0o644)
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-qm", "v")
	h := newRecordHarness(t, dir)
	require.NoError(t, h.copy("main"))
	p := filepath.Join(dir, "#notes")
	info, err := os.Lstat(p)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(p, []byte("bbbb"), 0o644))
	require.NoError(t, os.Chtimes(p, info.ModTime(), info.ModTime()))
	require.NoError(t, h.copy("main"))
	h.requireRecordMatchesCopy("main")
}

func TestRecordedCopyAcceptsIgnoredFilesVanishingDuringThePush(t *testing.T) {
	dir := newRacingRepo(t)
	for i := 0; i < 2000; i++ {
		writeTestFile(t, dir, fmt.Sprintf("node_modules/churn/f%d", i), "x", 0o644)
	}
	h := newRecordHarness(t, dir)
	require.NoError(t, h.copy("main"))
	h.onPush = func(n int) {
		go func() {
			time.Sleep(time.Millisecond)
			_ = os.RemoveAll(filepath.Join(dir, "node_modules", "churn"))
		}()
	}
	require.NoError(t, h.copy("main"), "an ignored build folder vanishing mid-copy is not a failure")
	h.requireRecordMatchesCopy("main")
}
