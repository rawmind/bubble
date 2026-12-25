package vm

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/copyrecord"
	"bubble/internal/export"
	"bubble/internal/export/exporttest"
)

const harnessGuestHome = "/home/lima"

type vmHarness struct {
	t        *testing.T
	cfg      config.Config
	host     string
	sandbox  string
	sources  map[string]string
	failRead bool
}

func newVMHarness(t *testing.T) *vmHarness {
	t.Helper()
	cfg := config.Config{
		MainRepo:       "proj",
		Name:           "bubble-exporttest-0000000000000000",
		SandboxDir:     realTestDir(t),
		BaseDir:        realTestDir(t),
		ContainerdUser: "wanderer",
	}
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))
	h := &vmHarness{t: t, cfg: cfg, host: hostRepoForRecordTest(t), sandbox: realTestDir(t), sources: map[string]string{}}
	h.sources[h.vmPath("")] = h.sandbox

	origEnsure, origShell, origOut, origJail, origProbe := ensureExistingVM, runShellExec, runShellOutput, runJailCommand, probeAddedRepos
	t.Cleanup(func() {
		ensureExistingVM, runShellExec, runShellOutput, runJailCommand, probeAddedRepos = origEnsure, origShell, origOut, origJail, origProbe
	})
	stubUnfinishedCopy(t, false)
	ensureExistingVM = func(string, config.Config) error { return nil }
	runShellExec = func(_ string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "nerdctl image inspect"):
			return nil, nil
		case joined == "sh -c echo $HOME":
			return []byte(harnessGuestHome + "\n"), nil
		}
		for _, a := range args {
			switch a {
			case "jail-check":
				return []byte("bubble-jail: ok\n"), nil
			case "jail-rm":
				return nil, nil
			}
		}
		return nil, fmt.Errorf("unexpected VM call: %q", args)
	}
	runShellOutput = func(name string, args ...string) ([]byte, []byte, error) {
		out, err := runShellExec(name, args...)
		return out, nil, err
	}
	runJailCommand = h.jail
	probeAddedRepos = func(_ string, cfg config.Config) (map[string]addedRepoState, error) {
		states := map[string]addedRepoState{}
		for _, r := range cfg.AddedRepos {
			states[r.Name] = addedRepoState{copied: true, source: r.Path}
		}
		return states, nil
	}
	return h
}

func basicVMHarness(t *testing.T) *vmHarness {
	t.Helper()
	h := newVMHarness(t)
	h.write(h.host, "src/a.go", "package a\n")
	h.commitAll(h.host)
	h.copyInto(h.host, h.sandbox, "")
	return h
}

func (h *vmHarness) vmPath(added string) string {
	if added == "" {
		return harnessGuestHome + "/" + workspaceRelPathFor(h.cfg.Name, h.cfg)
	}
	dest, _ := addedRepoPaths(harnessGuestHome, h.cfg.Name, h.cfg, added)
	return dest
}

func (h *vmHarness) write(dir, name, content string) {
	h.t.Helper()
	writeRecordTestFile(h.t, dir, name, content)
}

func (h *vmHarness) commitAll(dir string) {
	h.t.Helper()
	runGit(h.t, dir, "add", "-A")
	runGit(h.t, dir, "commit", "-q", "-m", "c")
}

func (h *vmHarness) addRepo(name string) (host, sandbox string) {
	h.t.Helper()
	host, sandbox = hostRepoForRecordTest(h.t), realTestDir(h.t)
	h.cfg.AddedRepos = append(h.cfg.AddedRepos, config.Repo{Name: name, Path: host, Writable: true})
	h.sources[h.vmPath(name)] = sandbox
	return host, sandbox
}

func (h *vmHarness) copyInto(source, dest, repo string) {
	h.t.Helper()
	job := copyrecord.Job{Source: source, Dir: copyRecordDir(h.cfg, copyRecordKey(repo)), Notices: io.Discard}
	require.NoError(h.t, copyrecord.Run(job, func() ([]string, error) {
		args := append([]string{"-a", "--delete"}, copyrecord.PushFlags()...)
		out, err := exec.Command("rsync", append(args, source+"/", dest+"/")...).CombinedOutput()
		return copyrecord.PushResult(out, err)
	}))
	require.NoError(h.t, defaultSaveCopyListing(lockFor(h.cfg), h.cfg.Name, h.cfg, h.vmPath(repo), job.Dir))
}

func (h *vmHarness) export(opts export.Options) (string, string, error) {
	h.t.Helper()
	var info bytes.Buffer
	opts.InfoWriter = &info
	var err error
	_, stderr := captureOutput(h.t, func() { err = ExportChanges(h.cfg.Name, h.cfg, h.host, opts) })
	return info.String(), stderr, err
}

func (h *vmHarness) jail(_ string, _ time.Duration, stdin []byte, consume func(io.Reader) error, args ...string) ([]byte, error) {
	if h.failRead {
		return []byte("simulated failure"), fmt.Errorf("exit status 1")
	}
	for _, a := range args {
		if rest, ok := strings.CutPrefix(a, "type=bind,src="); ok {
			src, _, _ := strings.Cut(rest, ",")
			root := h.sources[src]
			if root == "" {
				return nil, fmt.Errorf("no sandbox folder for %q", src)
			}
			out, err := exporttest.Answer(root, args[len(args)-1], stdin, 0)
			if err != nil {
				return nil, err
			}
			return nil, consume(bytes.NewReader(out))
		}
	}
	return nil, fmt.Errorf("no mount in %q", args)
}

func TestExportReadsEachRepoThroughItsOwnMount(t *testing.T) {
	h := basicVMHarness(t)
	apiHost, apiSandbox := h.addRepo("api")
	h.write(apiHost, "main.go", "package main\n")
	h.commitAll(apiHost)
	h.copyInto(apiHost, apiSandbox, "api")
	h.write(h.sandbox, "src/a.go", "package project\n")
	h.write(apiSandbox, "main.go", "package api\n")
	_, stderr, err := h.export(export.Options{Apply: true})
	require.NoError(t, err, stderr)
	require.Equal(t, "package project\n", readFile(t, filepath.Join(h.host, "src/a.go")))
	require.Equal(t, "package api\n", readFile(t, filepath.Join(apiHost, "main.go")))
}

func TestAReaderWithoutTheSandboxHomeReadsNothing(t *testing.T) {
	h := basicVMHarness(t)
	runJailCommand = func(string, time.Duration, []byte, func(io.Reader) error, ...string) ([]byte, error) {
		t.Fatal("the sandbox was read")
		return nil, nil
	}
	ws := &sandboxWorkspace{vmName: h.cfg.Name, cfg: h.cfg}
	require.NoError(t, ws.Lock(func() error {
		require.ErrorContains(t, ws.Reader("")(nil, "find .", nil), "home directory is not known yet")
		return nil
	}))
}

func TestExportStopsWhenACopyDidNotFinish(t *testing.T) {
	h := basicVMHarness(t)
	h.addRepo("api")
	probeAddedRepos = func(string, config.Config) (map[string]addedRepoState, error) {
		return map[string]addedRepoState{"api": {copying: true}}, nil
	}
	_, _, err := h.export(export.Options{})
	require.ErrorContains(t, err, "repo api is not fully copied")
	_, _, err = h.export(export.Options{Repo: "proj"})
	require.NoError(t, err, "the other repo can still be exported")
	stubUnfinishedCopy(t, true)
	_, _, err = h.export(export.Options{Repo: "proj"})
	require.ErrorContains(t, err, "did not finish")
}

func TestRemovingARepoChecksItForUnexportedChanges(t *testing.T) {
	h := basicVMHarness(t)
	apiHost, apiSandbox := h.addRepo("api")
	h.write(apiHost, "main.go", "package main\n")
	runGit(t, apiHost, "add", "-A")
	runGit(t, apiHost, "commit", "-q", "-m", "c")
	h.copyInto(apiHost, apiSandbox, "api")
	repo := h.cfg.AddedRepos[0]
	check := func() error {
		return refuseUnexportedRepoChanges(h.cfg.Name, h.cfg, repo, "refused", "export it first")
	}
	require.NoError(t, check(), "an untouched copy is safe to remove")

	h.write(apiSandbox, "main.go", "package changed\n")
	err := check()
	require.ErrorContains(t, err, "refused (")
	require.ErrorContains(t, err, "export it first")

	h.write(apiHost, "main.go", "package changed\n")
	require.NoError(t, check(), "changes already on the host are not lost")

	require.NoError(t, os.RemoveAll(copyRecordDir(h.cfg, copyRecordKey("api"))))
	err = check()
	require.ErrorContains(t, err, "could not check it for changes")
	require.True(t, strings.HasSuffix(err.Error(), "export it first"))
}

func TestShellWarnsWhenASandboxHasNoCopyRecord(t *testing.T) {
	h := basicVMHarness(t)
	var w strings.Builder
	defaultWarnMissingCopyRecords(&w, h.cfg)
	require.Empty(t, w.String())

	h.addRepo("api")
	h.cfg.AddedRepos = append(h.cfg.AddedRepos, config.Repo{Name: "docs", Path: t.TempDir()})
	defaultWarnMissingCopyRecords(&w, h.cfg)
	require.Contains(t, w.String(), `for repo api, so`)
	require.NotContains(t, w.String(), "docs", "a read-only repo is never exported")

	w.Reset()
	require.NoError(t, os.RemoveAll(copyRecordDir(h.cfg, "main")))
	defaultWarnMissingCopyRecords(&w, h.cfg)
	require.Contains(t, w.String(), "for the project, repo api")
	require.Contains(t, w.String(), "export it with the bubble version you used before")
}

func TestCopyInWarnsWhenTheListingCannotBeSaved(t *testing.T) {
	h := newVMHarness(t)
	h.write(h.host, "a.txt", "a\n")
	h.commitAll(h.host)
	var notices bytes.Buffer
	orig := workspaceNoticeWriter
	t.Cleanup(func() { workspaceNoticeWriter = orig })
	workspaceNoticeWriter = &notices
	h.failRead = true
	h.copyInto(h.host, h.sandbox, "")
	require.Contains(t, notices.String(), "could not save the list of copied files")
}

func TestRemovingARepoPassesWhenItsNewFilesAreOnTheHost(t *testing.T) {
	h := basicVMHarness(t)
	apiHost, apiSandbox := h.addRepo("api")
	h.write(apiHost, "main.go", "package main\n")
	runGit(t, apiHost, "add", "-A")
	runGit(t, apiHost, "commit", "-q", "-m", "c")
	h.copyInto(apiHost, apiSandbox, "api")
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
