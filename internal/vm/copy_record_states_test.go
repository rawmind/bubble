package vm

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/copyrecord"
)

func breakHostGit(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\necho 'xcrun: error: invalid active developer path' >&2\nexit 1\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755))
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
}

func TestBrokenHostGitIsNotAMissingRecord(t *testing.T) {
	h := basicVMHarness(t)
	h.write(h.sandbox, "src/a.go", "package changed\n")
	breakHostGit(t)

	_, _, err := h.export(ExportOptions{})
	require.ErrorContains(t, err, "invalid active developer path")
	require.ErrorContains(t, err, "do not run `bubble reset`")
	require.NotContains(t, err.Error(), "no record")

	var w strings.Builder
	defaultWarnMissingCopyRecords(&w, h.cfg)
	require.Contains(t, w.String(), "invalid active developer path")
	require.NotContains(t, w.String(), "older bubble")
}

func TestCopyInWithBrokenHostGitLeavesTheSandboxAlone(t *testing.T) {
	h := basicVMHarness(t)
	breakHostGit(t)
	runShellExec = func(_ string, args ...string) ([]byte, error) {
		return nil, fmt.Errorf("the VM must not be touched: %q", args)
	}
	require.ErrorContains(t, populateWorkspace(lockFor(h.cfg), h.cfg.Name, h.cfg, h.host), "git does not work")
	require.ErrorContains(t, copyAddedRepoLocked(lockFor(h.cfg), h.cfg.Name, h.cfg, config.Repo{Name: "api", Path: h.host}), "git does not work")
}

func TestExportSweepsWhatAKilledExportLeft(t *testing.T) {
	h := basicHarness(t)
	dir := copyRecordDir(h.cfg, "main")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "export-killed", "objects"), 0o700))
	_, _, err := h.export(ExportOptions{})
	require.NoError(t, err)
	left, err := filepath.Glob(filepath.Join(dir, "export-*"))
	require.NoError(t, err)
	require.Empty(t, left)
}

func TestRunWarnsAboutRecordsOnlyAfterCopyingNewRepos(t *testing.T) {
	h := basicVMHarness(t)
	lib, libSandbox := h.addRepo("lib")
	h.write(lib, "lib.go", "package lib\n")
	runGit(t, lib, "add", "-A")
	runGit(t, lib, "commit", "-q", "-m", "c")
	stageTestSSHConfig(t, h.cfg.Name)

	origState, origMarked, origSessions, origContainers, origCopy, origNotices, origWarn := probeWorkspaceState, workspaceSyncSentinelPresent, listLiveSessions, listProjectContainers, recordedCopy, workspaceNoticeWriter, warnMissingCopyRecords
	t.Cleanup(func() {
		probeWorkspaceState, workspaceSyncSentinelPresent, listLiveSessions, listProjectContainers, recordedCopy, workspaceNoticeWriter, warnMissingCopyRecords = origState, origMarked, origSessions, origContainers, origCopy, origNotices, origWarn
	})
	var notices strings.Builder
	workspaceNoticeWriter = &notices
	warnMissingCopyRecords = defaultWarnMissingCopyRecords
	probeWorkspaceState = func(string, config.Config, string) (workspaceState, error) { return workspacePopulated, nil }
	workspaceSyncSentinelPresent = func(string, config.Config) (bool, error) { return true, nil }
	listLiveSessions = func(string) ([]string, error) { return nil, nil }
	listProjectContainers = func(string) ([]ContainerRow, error) { return nil, nil }
	copied := false
	probeAddedRepos = func(string, config.Config) (map[string]addedRepoState, error) {
		return map[string]addedRepoState{"lib": {copied: copied, source: lib}}, nil
	}
	recordedCopy = func(job copyrecord.Job, _ func() ([]string, error)) error {
		copied = true
		return defaultRecordedCopy(job, func() ([]string, error) {
			args := append([]string{"-a", "--delete"}, copyrecord.PushFlags()...)
			out, err := exec.Command("rsync", append(args, lib+"/", libSandbox+"/")...).CombinedOutput()
			return copyrecord.PushResult(out, err)
		})
	}
	runShellExec = func(_ string, args ...string) ([]byte, error) {
		if strings.Join(args, " ") == "sh -c echo $HOME" {
			return []byte(harnessGuestHome + "\n"), nil
		}
		return nil, nil
	}
	_, err := prepareRunWorkspace(h.cfg.Name, h.cfg, h.host, WorkspaceResume)
	require.NoError(t, err, notices.String())
	require.True(t, copied)
	require.Contains(t, notices.String(), "copying repo lib")
	require.NotContains(t, notices.String(), "no record")

	require.NoError(t, os.RemoveAll(copyRecordDir(h.cfg, copyRecordKey("lib"))))
	_, err = prepareRunWorkspace(h.cfg.Name, h.cfg, h.host, WorkspaceResume)
	require.NoError(t, err)
	require.Contains(t, notices.String(), "no record of what was copied in for repo lib")
	require.Contains(t, notices.String(), "`bubble reset --repo lib`")
}

func stageTestSSHConfig(t *testing.T, vmName string) {
	t.Helper()
	dir := filepath.Join(os.Getenv("HOME"), ".lima", vmName)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ssh.config"), []byte("Host x\n"), 0o644))
}

func TestSymlinksCountAgainstTheExportLimitAndTheNoteIsShort(t *testing.T) {
	h := basicHarness(t)
	for i := range 50 {
		require.NoError(t, os.Symlink(strings.Repeat("t", 200), filepath.Join(h.sandbox, fmt.Sprintf("l%02d", i))))
	}
	_, stderr, err := h.export(ExportOptions{})
	require.NoError(t, err)
	require.Contains(t, stderr, "and 30 more")
	require.NotContains(t, stderr, `"l49"`)

	orig := maxPullTotalBytes
	t.Cleanup(func() { maxPullTotalBytes = orig })
	maxPullTotalBytes = 1000
	_, _, err = h.export(ExportOptions{})
	require.ErrorContains(t, err, "add up to more than")
}
