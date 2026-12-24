package vm

import (
	"archive/tar"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/copyrecord"
)

func subfolderHarness(t *testing.T) *exportHarness {
	t.Helper()
	h := newExportHarness(t)
	h.write(h.host, "outer.txt", "outside the project\n")
	h.host = filepath.Join(h.host, "proj")
	h.write(h.host, "src/a.go", "package a\n")
	h.write(h.host, "notes.txt", "only here\n")
	runGit(t, h.host, "add", "src")
	runGit(t, h.host, "commit", "-q", "-m", "c")
	h.copyIn()
	return h
}

func TestApplyLandsWhenTheProjectIsASubfolderOfARepo(t *testing.T) {
	h := subfolderHarness(t)
	h.write(h.sandbox, "src/a.go", "package applied\n")
	h.write(h.sandbox, "new.txt", "n\n")
	_, _, err := h.export(ExportOptions{Apply: true})
	require.NoError(t, err)
	require.Equal(t, "package applied\n", readFile(t, filepath.Join(h.host, "src/a.go")))
	require.Equal(t, "n\n", readFile(t, filepath.Join(h.host, "new.txt")))
	require.Equal(t, "outside the project\n", readFile(t, filepath.Join(filepath.Dir(h.host), "outer.txt")))
	again, _, err := h.export(ExportOptions{})
	require.NoError(t, err)
	require.Contains(t, again, "no changes")
}

func TestDeletionGuardWorksWhenTheProjectIsASubfolderOfARepo(t *testing.T) {
	h := subfolderHarness(t)
	require.NoError(t, os.Remove(filepath.Join(h.sandbox, "notes.txt")))
	require.NoError(t, os.Remove(filepath.Join(h.sandbox, "src/a.go")))
	_, stderr, err := h.export(ExportOptions{Apply: true})
	require.ErrorContains(t, err, "git cannot bring back")
	require.Contains(t, stderr, `"notes.txt" (untracked)`)
	require.NotContains(t, stderr, `"src/a.go"`)
}

func TestApplyThatLandsNothingKeepsTheRecordAndTheMarker(t *testing.T) {
	h := basicHarness(t)
	t0 := recordTree(t, h, "main")
	h.write(h.sandbox, "src/a.go", "package sandbox\n")
	orig := runHostGitApply
	t.Cleanup(func() { runHostGitApply = orig })
	runHostGitApply = func(dir string, patch []byte, args ...string) ([]byte, error) {
		for _, a := range args {
			if a == "--check" {
				return orig(dir, patch, args...)
			}
		}
		return nil, nil
	}
	_, _, err := h.export(ExportOptions{Apply: true})
	require.ErrorContains(t, err, "do not hold the patch's version")
	require.ErrorContains(t, err, `"src/a.go"`)
	require.Equal(t, t0, recordTree(t, h, "main"), "the record moves only when the host holds the patch")
	require.FileExists(t, filepath.Join(copyRecordDir(h.cfg, "main"), "apply-started"))
}

func TestASecondApplyCanAddToAFolderTheFirstCreated(t *testing.T) {
	h := basicHarness(t)
	h.write(h.sandbox, "newdir/a.txt", "a\n")
	_, _, err := h.export(ExportOptions{Apply: true})
	require.NoError(t, err)
	h.write(h.sandbox, "newdir/b.txt", "b\n")
	_, _, err = h.export(ExportOptions{Apply: true})
	require.NoError(t, err)
	require.Equal(t, "b\n", readFile(t, filepath.Join(h.host, "newdir/b.txt")))
}

func TestExportLeavesOutANewGitignoreGitIgnores(t *testing.T) {
	h := newExportHarness(t)
	h.write(h.host, ".gitignore", "node_modules/\n")
	h.write(h.host, "a.txt", "a\n")
	h.commitAll()
	h.copyIn()
	h.write(h.sandbox, "node_modules/p/.gitignore", "x\n")
	h.write(h.sandbox, "node_modules/p/index.js", "i\n")
	h.write(h.sandbox, ".cache/.gitignore", "*\n")
	h.write(h.sandbox, ".cache/data", "d\n")
	h.write(h.sandbox, "src/.gitignore", "*.tmp\n")
	h.write(h.sandbox, "src/x.tmp", "t\n")
	patch := h.patch(ExportOptions{})
	require.NotContains(t, patch, "node_modules")
	require.NotContains(t, patch, ".cache")
	require.NotContains(t, patch, "x.tmp")
	require.Contains(t, patch, "src/.gitignore", "a new .gitignore that is not ignored is exported and its rules apply")
}

func TestExportOfAFolderReplacedByASymlinkExportsTheSymlink(t *testing.T) {
	h := basicHarness(t)
	require.NoError(t, os.Rename(filepath.Join(h.sandbox, "src"), filepath.Join(h.sandbox, "real")))
	require.NoError(t, os.Symlink("real", filepath.Join(h.sandbox, "src")))
	patch := h.patch(ExportOptions{})
	require.Contains(t, patch, "diff --git a/src b/src\nnew file mode 120000", "the second look must not follow the symlinked folder")
	require.Contains(t, patch, "+++ b/real/a.go")
}

func TestExportStopsAtACopiedFileThatTurnsIntoAGitControlSymlink(t *testing.T) {
	h := basicHarness(t)
	h.write(h.sandbox, ".gitattributes", "* text\n")
	h.tarStream = func(names []string) []byte {
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		for _, n := range names {
			require.NoError(t, tw.WriteHeader(&tar.Header{Name: n, Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd", Mode: 0o777}))
		}
		require.NoError(t, tw.Close())
		b.WriteString("bubble-tar-end 0\n")
		return b.Bytes()
	}
	_, _, err := h.export(ExportOptions{})
	require.ErrorContains(t, err, "named like a git control file")
	require.NoFileExists(t, h.cfg.PatchFilePath())
}

func TestExportRefusesBadTarStreams(t *testing.T) {
	entry := func(tw *tar.Writer, name string, typ byte, body string) {
		hdr := &tar.Header{Name: name, Typeflag: typ, Mode: 0o644, Size: int64(len(body))}
		if typ == tar.TypeLink || typ == tar.TypeSymlink {
			hdr.Size, hdr.Linkname = 0, "README.md"
		}
		if typ == tar.TypeChar {
			hdr.Size = 0
		}
		require.NoError(t, tw.WriteHeader(hdr))
		if hdr.Size > 0 {
			_, _ = tw.Write([]byte(body))
		}
	}
	cases := map[string]func(names []string) []byte{
		"an entry nobody asked for": func(names []string) []byte {
			var b bytes.Buffer
			tw := tar.NewWriter(&b)
			entry(tw, names[0], tar.TypeReg, "x")
			entry(tw, "./extra.txt", tar.TypeReg, "x")
			_ = tw.Close()
			b.WriteString("bubble-tar-end 0\n")
			return b.Bytes()
		},
		"a different name": func(names []string) []byte {
			var b bytes.Buffer
			tw := tar.NewWriter(&b)
			entry(tw, "./other.txt", tar.TypeReg, "x")
			_ = tw.Close()
			b.WriteString("bubble-tar-end 0\n")
			return b.Bytes()
		},
		"a hard link": func(names []string) []byte {
			var b bytes.Buffer
			tw := tar.NewWriter(&b)
			entry(tw, names[0], tar.TypeLink, "")
			_ = tw.Close()
			b.WriteString("bubble-tar-end 0\n")
			return b.Bytes()
		},
		"a device": func(names []string) []byte {
			var b bytes.Buffer
			tw := tar.NewWriter(&b)
			entry(tw, names[0], tar.TypeChar, "")
			_ = tw.Close()
			b.WriteString("bubble-tar-end 0\n")
			return b.Bytes()
		},
		"a stream cut short": func(names []string) []byte {
			var b bytes.Buffer
			tw := tar.NewWriter(&b)
			require.NoError(t, tw.WriteHeader(&tar.Header{Name: names[0], Typeflag: tar.TypeReg, Mode: 0o644, Size: 100}))
			_, _ = tw.Write([]byte("short"))
			return b.Bytes()[:600]
		},
		"a bad trailer": func(names []string) []byte {
			var b bytes.Buffer
			tw := tar.NewWriter(&b)
			entry(tw, names[0], tar.TypeReg, "x")
			_ = tw.Close()
			b.WriteString("something else\n")
			return b.Bytes()
		},
		"no trailer": func(names []string) []byte {
			var b bytes.Buffer
			tw := tar.NewWriter(&b)
			entry(tw, names[0], tar.TypeReg, "x")
			_ = tw.Close()
			return b.Bytes()
		},
	}
	for name, stream := range cases {
		t.Run(name, func(t *testing.T) {
			h := basicHarness(t)
			h.write(h.sandbox, "src/a.go", "package changed\n")
			h.tarStream = stream
			_, _, err := h.export(ExportOptions{})
			require.Error(t, err)
			require.NoFileExists(t, h.cfg.PatchFilePath())
		})
	}
}

func TestAMarkerWhoseApplyWasRecordedIsDropped(t *testing.T) {
	h := basicHarness(t)
	rec, err := copyrecord.Open(copyRecordDir(h.cfg, "main"))
	require.NoError(t, err)
	require.NoError(t, rec.WriteMarker(rec.Tree, h.cfg.PatchFilePath()))
	info, _, err := h.export(ExportOptions{Pending: PendingDropped})
	require.NoError(t, err)
	require.Contains(t, info, "had finished and was recorded")
	require.NoFileExists(t, filepath.Join(rec.Dir, "apply-started"))

	require.NoError(t, rec.WriteMarker(rec.Tree, h.cfg.PatchFilePath()))
	h.write(h.sandbox, "src/a.go", "package changed\n")
	require.Contains(t, h.patch(ExportOptions{}), "+package changed", "an export after a crash between recording and removing the marker goes on")
	require.NoFileExists(t, filepath.Join(rec.Dir, "apply-started"))
}

func TestAMarkerSurvivesACopyInThatFailsEarly(t *testing.T) {
	h := basicHarness(t)
	rec, err := copyrecord.Open(copyRecordDir(h.cfg, "main"))
	require.NoError(t, err)
	require.NoError(t, rec.WriteMarker(strings.Repeat("1", 40), h.cfg.PatchFilePath()))
	job := copyrecord.Job{Source: filepath.Join(h.host, "missing"), Dir: rec.Dir, Notices: &bytes.Buffer{}}
	require.Error(t, copyrecord.Run(job, func() ([]string, error) { return nil, nil }))
	require.FileExists(t, filepath.Join(rec.Dir, "apply-started"), "a copy-in that never replaced the record keeps the apply marker")
}

func TestExportWithoutAListingDoesNotCountUnchangedFilesAgainstTheLimits(t *testing.T) {
	h := newExportHarness(t)
	h.write(h.host, "big.bin", strings.Repeat("b", 64))
	h.write(h.host, "a.txt", "a\n")
	h.commitAll()
	h.copyIn()
	require.NoError(t, os.Remove(filepath.Join(copyRecordDir(h.cfg, "main"), "listing")))
	origFile, origTotal := maxPullFileBytes, maxPullTotalBytes
	t.Cleanup(func() { maxPullFileBytes, maxPullTotalBytes = origFile, origTotal })
	maxPullFileBytes, maxPullTotalBytes = 16, 16
	h.write(h.sandbox, "a.txt", "changed\n")
	_, stderr, err := h.export(ExportOptions{})
	require.NoError(t, err, stderr)
	require.Contains(t, readFile(t, h.cfg.PatchFilePath()), "+changed")
	require.Contains(t, stderr, "no saved list of the copied files")

	h.write(h.sandbox, "big.bin", strings.Repeat("c", 65))
	_, _, err = h.export(ExportOptions{})
	require.ErrorContains(t, err, `"big.bin"`, "a copied file that changed size counts again")
}

func TestApplyWithoutAListingSavesOne(t *testing.T) {
	h := basicHarness(t)
	require.NoError(t, os.Remove(filepath.Join(copyRecordDir(h.cfg, "main"), "listing")))
	h.write(h.sandbox, "src/a.go", "package applied\n")
	_, _, err := h.export(ExportOptions{Apply: true})
	require.NoError(t, err)
	h.pulled = nil
	info, _, err := h.export(ExportOptions{})
	require.NoError(t, err)
	require.Contains(t, info, "no changes")
	require.Empty(t, h.pulled)
}

func TestCopyInWarnsWhenTheListingCannotBeSaved(t *testing.T) {
	h := newExportHarness(t)
	h.write(h.host, "a.txt", "a\n")
	h.commitAll()
	var notices bytes.Buffer
	orig := workspaceNoticeWriter
	t.Cleanup(func() { workspaceNoticeWriter = orig })
	workspaceNoticeWriter = &notices
	h.failList = true
	h.copyIn()
	require.Contains(t, notices.String(), "could not save the list of copied files")
}

func TestApplyNeverOpensHiddenHostFiles(t *testing.T) {
	h := newExportHarness(t)
	h.write(h.host, ".bubbleignore", ".env\nsecret/\n")
	h.write(h.host, "a.txt", "a\n")
	h.commitAll()
	h.write(h.host, ".env", "TOKEN=1\n")
	h.write(h.host, "secret/key", "k\n")
	h.copyIn()
	for _, p := range []string{".env", "secret/key"} {
		require.NoError(t, os.Chmod(filepath.Join(h.host, p), 0o000))
	}
	t.Cleanup(func() {
		_ = os.Chmod(filepath.Join(h.host, ".env"), 0o600)
		_ = os.Chmod(filepath.Join(h.host, "secret/key"), 0o600)
	})
	h.write(h.sandbox, "a.txt", "changed\n")
	h.write(h.sandbox, ".env", "TOKEN=agent\n")
	_, _, err := h.export(ExportOptions{Apply: true})
	require.NoError(t, err, "a hidden host file that bubble opened would fail with permission denied")
	require.Equal(t, "changed\n", readFile(t, filepath.Join(h.host, "a.txt")))
}

func TestApplyRechecksDeletionsJustBeforeApplying(t *testing.T) {
	h := basicHarness(t)
	require.NoError(t, os.Remove(filepath.Join(h.sandbox, "src/b.go")))
	target := exportTarget{name: h.cfg.MainRepo, hostDir: h.host, defaultPath: h.cfg.PatchFilePath(), recordDir: copyRecordDir(h.cfg, "main")}
	targets := []exportTarget{target}
	require.NoError(t, resolveTargetPaths(h.cfg.Name, h.cfg, targets))
	var err error
	_, stderr := captureOutput(t, func() {
		err = withWorkspaceLock(h.cfg, func(lock workspaceLock) error {
			r, berr := buildExportRetrying(lock, h.cfg.Name, h.cfg, targets[0], false, false)
			if berr != nil {
				return berr
			}
			defer r.close()
			require.Empty(t, r.unrecoverable)
			h.write(h.host, "src/b.go", "package b\n\nfunc Unsaved() {}\n")
			return applyExports(h.cfg, []*builtExport{r}, ExportOptions{Apply: true}, &bytes.Buffer{}, false)
		})
	})
	require.ErrorContains(t, err, "no host repo was changed")
	require.Contains(t, stderr, `"src/b.go" (uncommitted changes)`)
	require.FileExists(t, filepath.Join(h.host, "src/b.go"))
}

func TestApplyRefusalNamesHostAttributes(t *testing.T) {
	h := basicHarness(t)
	h.write(h.host, ".gitattributes", "*.go eol=crlf\n")
	h.write(h.sandbox, "src/a.go", "package sandbox\n")
	h.write(h.host, "src/a.go", "package host\n")
	_, _, err := h.export(ExportOptions{Apply: true})
	require.ErrorContains(t, err, "cannot apply cleanly")
	require.ErrorContains(t, err, fmt.Sprintf("%q (eol=crlf)", "src/a.go"))
}

func numberedLines(from, to int) string {
	var b strings.Builder
	for i := from; i <= to; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	return b.String()
}

func TestApplyLandsOnAHostFileThatDriftedSinceTheCopy(t *testing.T) {
	h := newExportHarness(t)
	h.write(h.host, "big.txt", numberedLines(1, 60))
	h.commitAll()
	h.copyIn()
	t0 := recordTree(t, h, "main")
	h.write(h.host, "big.txt", "host one\nhost two\nhost three\n"+numberedLines(1, 60))
	h.write(h.sandbox, "big.txt", numberedLines(1, 59)+"agent line\n")
	info, _, err := h.export(ExportOptions{Apply: true})
	require.NoError(t, err)
	require.Contains(t, info, "changes applied")
	got := readFile(t, filepath.Join(h.host, "big.txt"))
	require.True(t, strings.HasPrefix(got, "host one\n"), "the host's own edit stays")
	require.True(t, strings.HasSuffix(got, "line 59\nagent line\n"), "the agent's edit landed at an offset")
	require.NotEqual(t, t0, recordTree(t, h, "main"))
	require.NoFileExists(t, filepath.Join(copyRecordDir(h.cfg, "main"), "apply-started"))
}

func TestApplyLandsANewFileTheHostWritesWithCRLF(t *testing.T) {
	h := newExportHarness(t)
	h.write(h.host, ".gitattributes", "*.bat text eol=crlf\n")
	h.write(h.host, "a.txt", "a\n")
	h.commitAll()
	h.copyIn()
	t0 := recordTree(t, h, "main")
	h.write(h.sandbox, "run.bat", "echo hi\n")
	_, _, err := h.export(ExportOptions{Apply: true})
	require.NoError(t, err)
	require.Equal(t, "echo hi\r\n", readFile(t, filepath.Join(h.host, "run.bat")))
	require.NotEqual(t, t0, recordTree(t, h, "main"))
	require.NoFileExists(t, filepath.Join(copyRecordDir(h.cfg, "main"), "apply-started"))
}

func TestApplyLandsOnAFileTheUserMadeExecutable(t *testing.T) {
	h := basicHarness(t)
	t0 := recordTree(t, h, "main")
	require.NoError(t, os.Chmod(filepath.Join(h.host, "src/a.go"), 0o755))
	h.write(h.sandbox, "src/a.go", "package applied\n")
	_, _, err := h.export(ExportOptions{Apply: true})
	require.NoError(t, err)
	require.Equal(t, "package applied\n", readFile(t, filepath.Join(h.host, "src/a.go")))
	require.NotEqual(t, t0, recordTree(t, h, "main"))
}

func TestApplyThatLandsNothingNamesHostAttributes(t *testing.T) {
	h := basicHarness(t)
	h.write(h.host, ".gitattributes", "*.go eol=crlf\n")
	h.write(h.sandbox, "src/a.go", "package sandbox\n")
	orig := runHostGitApply
	t.Cleanup(func() { runHostGitApply = orig })
	runHostGitApply = func(dir string, patch []byte, args ...string) ([]byte, error) {
		for _, a := range args {
			if a == "--check" {
				return orig(dir, patch, args...)
			}
		}
		return nil, nil
	}
	_, _, err := h.export(ExportOptions{Apply: true})
	require.ErrorContains(t, err, "do not hold the patch's version")
	require.ErrorContains(t, err, fmt.Sprintf("%q (eol=crlf)", "src/a.go"))
}

func TestApplyThatLandsOnlySomePathsIsCaught(t *testing.T) {
	h := basicHarness(t)
	t0 := recordTree(t, h, "main")
	require.NoError(t, os.Chmod(filepath.Join(h.host, "src/a.go"), 0o755))
	h.write(h.sandbox, "src/a.go", "package agent\n")
	h.write(h.sandbox, "src/b.go", "package agentb\n")
	orig := runHostGitApply
	t.Cleanup(func() { runHostGitApply = orig })
	runHostGitApply = func(dir string, patch []byte, args ...string) ([]byte, error) {
		for _, a := range args {
			if a == "--check" {
				return orig(dir, patch, args...)
			}
		}
		return orig(dir, patch, append(args, "--include=src/a.go")...)
	}
	_, _, err := h.export(ExportOptions{Apply: true})
	require.ErrorContains(t, err, "do not hold the patch's version")
	require.ErrorContains(t, err, `do not hold the patch's version: "src/b.go"`, "only the path that did not land is named")
	require.Equal(t, t0, recordTree(t, h, "main"))
	require.FileExists(t, filepath.Join(copyRecordDir(h.cfg, "main"), "apply-started"))
}

func TestExportGoesOnAfterThePatchWasAppliedByHand(t *testing.T) {
	h := basicHarness(t)
	h.write(h.sandbox, "src/a.go", "package changed\n")
	h.write(h.sandbox, "docs/new.md", "# new\n")
	h.patch(ExportOptions{})
	runGit(t, h.host, "apply", h.cfg.PatchFilePath())

	_, stderr, err := h.export(ExportOptions{})
	require.NoError(t, err, stderr)
	require.Contains(t, readFile(t, h.cfg.PatchFilePath()), "docs/new.md", "the patch is still the whole change since the copy")
	_, _, err = h.export(ExportOptions{DryRun: true})
	require.NoError(t, err)
	target := filepath.Join(t.TempDir(), "again.patch")
	_, _, err = h.export(ExportOptions{Output: target})
	require.NoError(t, err)

	h.write(h.host, "docs/new.md", "# edited on the host\n")
	_, _, err = h.export(ExportOptions{})
	require.ErrorContains(t, err, `"docs/new.md"`)
	require.ErrorContains(t, err, "bubble run --sync")
	require.ErrorContains(t, err, "bubble reset")
	require.ErrorContains(t, err, "discard")
}

func TestAnAddedFileEqualToAHiddenHostFileIsStillRefused(t *testing.T) {
	h := newExportHarness(t)
	h.write(h.host, ".bubbleignore", ".env\n")
	h.write(h.host, ".env", "TOKEN=host\n")
	h.write(h.host, "a.txt", "a\n")
	h.commitAll()
	h.copyIn()
	require.NoError(t, os.WriteFile(filepath.Join(h.host, ".bubbleignore"), nil, 0o644))
	h.write(h.sandbox, ".bubbleignore", "")
	h.write(h.sandbox, ".env", "TOKEN=host\n")
	_, stderr, err := h.export(ExportOptions{})
	require.NoError(t, err)
	require.NotContains(t, readFile(t, h.cfg.PatchFilePath()), "TOKEN", "a path the copy's rules hid is never compared with the host file")
	require.Contains(t, stderr, "matched by .bubbleignore")

	if !caseInsensitive(t, h.host) {
		return
	}
	require.NoError(t, os.Remove(filepath.Join(h.sandbox, ".env")))
	h.write(h.sandbox, ".ENV", "TOKEN=host\n")
	_, _, err = h.export(ExportOptions{})
	require.ErrorContains(t, err, `".ENV"`)
	require.ErrorContains(t, err, "cannot be applied safely")
}

func TestRemovingARepoPassesWhenItsNewFilesAreOnTheHost(t *testing.T) {
	h := basicHarness(t)
	apiHost, apiSandbox := h.addRepo("api")
	h.write(apiHost, "main.go", "package main\n")
	runGit(t, apiHost, "add", "-A")
	runGit(t, apiHost, "commit", "-q", "-m", "c")
	h.copyInto(apiHost, apiSandbox, copyRecordKey("api"), h.vmPath("api"))
	repo := h.cfg.AddedRepos[0]
	check := func() error {
		return refuseUnexportedRepoChanges(h.cfg.Name, h.cfg, repo, "refused", "export it first")
	}
	h.write(apiSandbox, "main.go", "package changed\n")
	h.write(apiSandbox, "extra.go", "package extra\n")
	require.ErrorContains(t, check(), "refused (")
	h.write(apiHost, "main.go", "package changed\n")
	h.write(apiHost, "extra.go", "package extra\n")
	require.NoError(t, check(), "a new file that is already on the host is not lost")
	require.NoError(t, os.Chmod(filepath.Join(apiHost, "main.go"), 0o755))
	require.NoError(t, check(), "a patch applied onto a host file that differs in a way the patch does not touch is on the host")
	require.NoError(t, os.Chmod(filepath.Join(apiHost, "main.go"), 0o644))
	h.write(apiHost, "extra.go", "package other\n")
	err := check()
	require.ErrorContains(t, err, "could not check it for changes")
	require.ErrorContains(t, err, "extra.go")
}

func TestExportHonoursGitignoreFilesAboveTheProjectFolder(t *testing.T) {
	h := newExportHarness(t)
	h.write(h.host, ".gitignore", "*.log\n/apps/proj/out/\n")
	h.write(h.host, "apps/.gitignore", "scratch/\n")
	h.host = filepath.Join(h.host, "apps", "proj")
	h.write(h.host, "src/a.go", "package a\n")
	runGit(t, h.host, "add", "-A", ":/")
	runGit(t, h.host, "commit", "-q", "-m", "c")
	h.copyIn()
	h.write(h.sandbox, "debug.log", "l\n")
	h.write(h.sandbox, "src/deep.log", "l\n")
	h.write(h.sandbox, "out/gen.txt", "g\n")
	h.write(h.sandbox, "scratch/s.txt", "s\n")
	h.write(h.sandbox, "src/out/kept.txt", "k\n")
	h.write(h.sandbox, "keep.txt", "k\n")
	_, stderr, err := h.export(ExportOptions{})
	require.NoError(t, err, stderr)
	patch := readFile(t, h.cfg.PatchFilePath())
	require.Contains(t, patch, "b/keep.txt")
	require.Contains(t, patch, "b/src/out/kept.txt", "a rule anchored above the project applies only where it points")
	for _, gone := range []string{"debug.log", "deep.log", "gen.txt", "scratch"} {
		require.NotContains(t, patch, gone)
	}
	require.Contains(t, stderr, "4 ignored by git")
}

func TestApplyDoesNotFollowGitVariablesInTheEnvironment(t *testing.T) {
	h := subfolderHarness(t)
	other := realTestDir(t)
	runGit(t, other, "init", "-q")
	runGit(t, other, "commit", "-q", "--allow-empty", "-m", "other")
	h.write(h.sandbox, "src/a.go", "package applied\n")
	h.write(h.sandbox, "new.txt", "n\n")
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	_, stderr, err := h.export(ExportOptions{Apply: true})
	require.NoError(t, err)
	require.Equal(t, "n\n", readFile(t, filepath.Join(h.host, "new.txt")))
	require.NoFileExists(t, filepath.Join(h.host, "proj", "new.txt"))
	require.NotContains(t, stderr, "the host moved from commit", "the host commit is read from the project's repo")
}

func TestHostApplyArgsKeepSpacesAroundTheFolderName(t *testing.T) {
	root := hostRepoForRecordTest(t)
	dir := filepath.Join(root, " proj ")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	args, err := hostApplyArgs(dir)
	require.NoError(t, err)
	require.Contains(t, args, "--directory= proj ")
}

func TestApplyKeepsNoHintForAFileTheNewRulesHeldBack(t *testing.T) {
	h := basicHarness(t)
	h.write(h.host, ".bubbleignore", "src/b.go\n")
	h.write(h.sandbox, "src/b.go", "package agent\n")
	h.write(h.sandbox, "src/a.go", "package changed\n")
	_, _, err := h.export(ExportOptions{Apply: true})
	require.NoError(t, err)
	require.Equal(t, "package b\n", readFile(t, filepath.Join(h.host, "src/b.go")))

	require.NoError(t, os.Remove(filepath.Join(h.host, ".bubbleignore")))
	patch := h.patch(ExportOptions{})
	require.Contains(t, patch, "+package agent", "once the rule is gone, the edit it held back is exported")
}

func TestExportAcceptsACopiedSymlinkNamedLikeAGitControlFile(t *testing.T) {
	h := newExportHarness(t)
	h.write(h.host, "shared/attrs", "* text\n")
	h.write(h.host, "a.txt", "a\n")
	require.NoError(t, os.Symlink("shared/attrs", filepath.Join(h.host, ".gitattributes")))
	require.NoError(t, os.Symlink("../shared/attrs", filepath.Join(h.host, "shared/.gitignore")))
	h.commitAll()
	var notices bytes.Buffer
	orig := workspaceNoticeWriter
	t.Cleanup(func() { workspaceNoticeWriter = orig })
	workspaceNoticeWriter = &notices
	h.copyIn()
	require.Empty(t, notices.String(), "the listing of such a copy is saved")
	_, ok := savedListingFor(t, h)
	require.True(t, ok)

	h.write(h.sandbox, "a.txt", "changed\n")
	patch := h.patch(ExportOptions{})
	require.Contains(t, patch, "+changed")
	require.NotContains(t, patch, "gitattributes")

	require.NoError(t, os.Remove(filepath.Join(copyRecordDir(h.cfg, "main"), "listing")))
	patch = h.patch(ExportOptions{})
	require.Contains(t, patch, "+changed", "without hints the unchanged link is read and still accepted")
	require.NotContains(t, patch, "gitattributes")

	require.NoError(t, os.Remove(filepath.Join(h.sandbox, ".gitattributes")))
	require.NoError(t, os.Symlink("/etc/passwd", filepath.Join(h.sandbox, ".gitattributes")))
	_, _, err := h.export(ExportOptions{})
	require.ErrorContains(t, err, "named like a git control file", "a copied link with a new target is refused")

	require.NoError(t, os.Remove(filepath.Join(h.sandbox, ".gitattributes")))
	require.NoError(t, os.Symlink("shared/attrs", filepath.Join(h.sandbox, ".gitattributes")))
	require.NoError(t, os.Symlink("a.txt", filepath.Join(h.sandbox, "shared/.mailmap")))
	_, _, err = h.export(ExportOptions{})
	require.ErrorContains(t, err, "named like a git control file", "a new link is refused")
	require.ErrorContains(t, err, `shared/.mailmap`)
}

func savedListingFor(t *testing.T, h *exportHarness) ([]byte, bool) {
	t.Helper()
	rec, err := copyrecord.Open(copyRecordDir(h.cfg, "main"))
	require.NoError(t, err)
	return rec.SavedListing()
}

func TestDryRunPrintsTheDiffstatOneFilePerLine(t *testing.T) {
	h := basicHarness(t)
	h.write(h.sandbox, "src/a.go", "package changed\n")
	h.write(h.sandbox, "new\x1b[31m.txt", "n\n")
	info, _, err := h.export(ExportOptions{DryRun: true})
	require.NoError(t, err)
	require.Regexp(t, `(?m)^ src/a\.go +\| +2 \+-$`, info)
	require.Regexp(t, `(?m)^ 2 files changed, 2 insertions\(\+\), 1 deletion\(-\)$`, info)
	require.NotContains(t, info, "\x1b", "control characters never reach the terminal")
}

func TestExportWithoutAListingSkipsACopiedIgnoredFileTheAgentUnignored(t *testing.T) {
	h := newExportHarness(t)
	h.write(h.host, ".gitignore", "build/\n")
	h.write(h.host, "build/out.txt", "o\n")
	h.write(h.host, "a.txt", "a\n")
	h.commitAll()
	h.copyIn()
	require.NoError(t, os.Remove(filepath.Join(copyRecordDir(h.cfg, "main"), "listing")))
	h.write(h.sandbox, ".gitignore", "")
	h.write(h.sandbox, "build/out.txt", "changed\n")
	h.write(h.sandbox, "build/fresh.txt", "f\n")
	_, stderr, err := h.export(ExportOptions{})
	require.NoError(t, err, stderr)
	patch := readFile(t, h.cfg.PatchFilePath())
	require.NotContains(t, patch, "build/out.txt")
	require.Contains(t, patch, "build/fresh.txt", "a file the host does not have is still a new file")
	require.Contains(t, stderr, "copied in although git ignored them")
	require.Contains(t, stderr, `"build/out.txt"`)
}

func TestExportWithoutAListingStillRefusesANewFileOverAHostFileGitDoesNotIgnore(t *testing.T) {
	h := basicHarness(t)
	require.NoError(t, os.Remove(filepath.Join(copyRecordDir(h.cfg, "main"), "listing")))
	h.write(h.host, "later.txt", "made on the host after the copy\n")
	h.write(h.sandbox, "later.txt", "agent\n")
	_, _, err := h.export(ExportOptions{})
	require.ErrorContains(t, err, `"later.txt"`)
	require.ErrorContains(t, err, "cannot be applied safely")
}

func TestExportWarnsAndApplyRefusesAPatchThatTouchesBubbleignore(t *testing.T) {
	cases := map[string]func(h *exportHarness){
		"changes": func(h *exportHarness) { h.write(h.sandbox, ".bubbleignore", "") },
		"deletes": func(h *exportHarness) { require.NoError(t, os.Remove(filepath.Join(h.sandbox, ".bubbleignore"))) },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			h := newExportHarness(t)
			h.write(h.host, ".bubbleignore", "secret/\n")
			h.write(h.host, "a.txt", "a\n")
			h.commitAll()
			h.copyIn()
			t0 := recordTree(t, h, "main")
			change(h)
			h.write(h.sandbox, "a.txt", "changed\n")
			for _, opts := range []ExportOptions{{}, {DryRun: true}} {
				_, stderr, err := h.export(opts)
				require.NoError(t, err)
				require.Contains(t, stderr, "bubble: warning: the patch "+name+" .bubbleignore")
				require.Contains(t, stderr, "the next copy into the sandbox")
			}
			_, _, err := h.export(ExportOptions{Apply: true})
			require.ErrorContains(t, err, ".bubbleignore")
			require.ErrorContains(t, err, "bubble export -o <file>")
			require.ErrorContains(t, err, "git apply")
			require.Equal(t, "secret/\n", readFile(t, filepath.Join(h.host, ".bubbleignore")))
			require.Equal(t, "a\n", readFile(t, filepath.Join(h.host, "a.txt")), "nothing of the patch is applied")
			require.Equal(t, t0, recordTree(t, h, "main"))
			require.NoFileExists(t, filepath.Join(copyRecordDir(h.cfg, "main"), "apply-started"))
		})
	}
}

func TestExportWarnsAboutANewBubbleignoreInAnyLetterCase(t *testing.T) {
	h := basicHarness(t)
	h.write(h.sandbox, ".BubbleIgnore", "src/\n")
	_, stderr, err := h.export(ExportOptions{})
	require.NoError(t, err)
	require.Contains(t, stderr, `bubble: warning: the patch adds .bubbleignore (as ".BubbleIgnore")`)
	_, _, err = h.export(ExportOptions{Apply: true})
	require.ErrorContains(t, err, "bubble export -o <file>")
	require.NoFileExists(t, filepath.Join(h.host, ".BubbleIgnore"))

	require.NoError(t, os.Remove(filepath.Join(h.sandbox, ".BubbleIgnore")))
	h.write(h.sandbox, "src/.bubbleignore", "x\n")
	_, stderr, err = h.export(ExportOptions{Apply: true})
	require.NoError(t, err, "only the top-level file is read by the copy")
	require.NotContains(t, stderr, "the patch adds .bubbleignore")
}
