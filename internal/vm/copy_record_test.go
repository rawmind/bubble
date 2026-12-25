package vm

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/copyrecord"
)

func TestCopyRecordKey(t *testing.T) {
	require.Equal(t, "main", copyRecordKey(""))
	require.Equal(t, "repo-api", copyRecordKey("api"))
	require.Equal(t, "repo-org+api", copyRecordKey("org/api"))
	cfg := config.Config{SandboxDir: "/sb"}
	require.Equal(t, "/sb/base/repo-api", copyRecordDir(cfg, "repo-api"))
}

func realTestDir(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	return d
}

func writeRecordTestFile(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
}

func hostRepoForRecordTest(t *testing.T) string {
	t.Helper()
	home := realTestDir(t)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := realTestDir(t)
	out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput()
	require.NoError(t, err, string(out))
	return dir
}

func requireCopyRecord(t *testing.T, dir string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "record.json"))
	require.NoError(t, err)
	var meta struct {
		Tree string `json:"tree"`
	}
	require.NoError(t, json.Unmarshal(data, &meta))
	require.Regexp(t, regexp.MustCompile(`^[0-9a-f]{40}$`), meta.Tree)
}

func TestSyncDirHandsTheJobToTheRecordedCopy(t *testing.T) {
	t.Setenv("HOME", realTestDir(t))
	cfg := syncWorkspaceTestConfig(t)
	origRec, origExec, origPush := recordedCopy, runShellExec, runRsyncPush
	t.Cleanup(func() { recordedCopy, runShellExec, runRsyncPush = origRec, origExec, origPush })
	runShellExec = func(string, ...string) ([]byte, error) { return nil, nil }
	pushed := 0
	var pushArgs []string
	runRsyncPush = func(args ...string) ([]byte, error) { pushed++; pushArgs = args; return nil, nil }
	writeRecordTestFile(t, filepath.Join(os.Getenv("HOME"), ".lima", "vm"), "ssh.config", "Host x\n")
	src := realTestDir(t)
	writeRecordTestFile(t, src, ".bubbleignore", "skip/\n!skip/keep\n*.log\n")
	var got copyrecord.Job
	recordedCopy = func(job copyrecord.Job, push func() ([]string, error)) error {
		got = job
		_, err := push()
		return err
	}
	require.NoError(t, syncDir(lockFor(cfg), "vm", cfg, src, "/dest", copyRecordKey("api")))
	require.Equal(t, filepath.Join(cfg.SandboxDir, "base", "repo-api"), got.Dir)
	require.Equal(t, src, got.Source)
	require.Equal(t, []string{"skip/", "!skip/keep", "*.log"}, got.IgnoreRules)
	require.Equal(t, []string{"--include", "skip/keep", "--exclude", "skip/", "--exclude", "*.log"}, got.Filters)
	joined := strings.Join(pushArgs, "\x00")
	require.Contains(t, joined, strings.Join(got.Filters, "\x00"), "the push uses the filters the probe gets")
	require.Contains(t, joined, strings.Join(copyrecord.PushFlags(), "\x00"))
	require.Equal(t, []string{src + "/", "lima-vm:/dest/"}, pushArgs[len(pushArgs)-2:], "the push flags go before the source and destination")
	require.Equal(t, workspaceNoticeWriter, got.Notices)
	require.Equal(t, 1, pushed)
}

func TestSyncDirWritesARecordThroughTheRealStep(t *testing.T) {
	dir := hostRepoForRecordTest(t)
	writeRecordTestFile(t, dir, "a", "1")
	t.Setenv("HOME", realTestDir(t))
	cfg := syncWorkspaceTestConfig(t)
	dest := realTestDir(t)
	origRec, origExec, origPush := recordedCopy, runShellExec, runRsyncPush
	t.Cleanup(func() { recordedCopy, runShellExec, runRsyncPush = origRec, origExec, origPush })
	recordedCopy = defaultRecordedCopy
	runShellExec = func(string, ...string) ([]byte, error) { return nil, nil }
	var calls [][]string
	var during, afterCall func(call int)
	runRsyncPush = func(args ...string) ([]byte, error) {
		calls = append(calls, args)
		if during != nil {
			during(len(calls))
		}
		var local []string
		for i := 0; i < len(args); i++ {
			switch {
			case args[i] == "-e":
				i++
			case strings.HasPrefix(args[i], "--rsync-path="):
			case args[i] == "lima-vm:"+dest+"/":
				local = append(local, dest+"/")
			default:
				local = append(local, args[i])
			}
		}
		out, err := exec.Command("rsync", local...).CombinedOutput()
		if afterCall != nil {
			afterCall(len(calls))
		}
		return out, err
	}
	writeRecordTestFile(t, filepath.Join(os.Getenv("HOME"), ".lima", "vm"), "ssh.config", "Host x\n")
	require.NoError(t, syncDir(lockFor(cfg), "vm", cfg, dir, dest, copyRecordKey("")))
	requireCopyRecord(t, copyRecordDir(cfg, "main"))
	require.FileExists(t, filepath.Join(dest, "a"))
	require.Len(t, calls, 1)
	require.Contains(t, calls[0], "--ignore-times", "every push compares every file")

	info, _ := os.Lstat(filepath.Join(dir, "a"))
	writeRecordTestFile(t, dir, "a", "2")
	require.NoError(t, os.Chtimes(filepath.Join(dir, "a"), info.ModTime(), info.ModTime()))
	calls = nil
	require.NoError(t, syncDir(lockFor(cfg), "vm", cfg, dir, dest, copyRecordKey("")))
	require.Len(t, calls, 1)
	data, err := os.ReadFile(filepath.Join(dest, "a"))
	require.NoError(t, err)
	require.Equal(t, "2", string(data), "a same-size edit that kept its mtime still reaches the copy")

	calls = nil
	during = func(call int) {
		if call == 1 {
			writeRecordTestFile(t, dir, "ghost", "boo")
		}
	}
	afterCall = func(call int) {
		if call == 1 {
			require.NoError(t, os.Remove(filepath.Join(dir, "ghost")))
		}
	}
	require.NoError(t, syncDir(lockFor(cfg), "vm", cfg, dir, dest, copyRecordKey("")))
	require.GreaterOrEqual(t, len(calls), 2, "syncDir reports what rsync sent, so a file the probe never saw makes bubble copy again")
	require.NoFileExists(t, filepath.Join(dest, "ghost"))

	calls, during, afterCall = nil, nil, nil
	real := runRsyncPush
	runRsyncPush = func(args ...string) ([]byte, error) {
		out, err := real(args...)
		require.NoError(t, err, string(out))
		failed := exec.Command("sh", "-c", "exit 23").Run()
		return append(out, []byte("rsync(1): error: node_modules/x: open (2) in /p: No such file or directory\n")...), failed
	}
	require.NoError(t, syncDir(lockFor(cfg), "vm", cfg, dir, dest, copyRecordKey("")), "a file that vanished during the push does not fail it")
	runRsyncPush = func(args ...string) ([]byte, error) {
		failed := exec.Command("sh", "-c", "exit 23").Run()
		return []byte("rsync(1): error: a: Permission denied\n"), failed
	}
	require.ErrorContains(t, syncDir(lockFor(cfg), "vm", cfg, dir, dest, copyRecordKey("")), "Failed to sync project into sandbox")
}

func TestTheDefaultCopyStepIsTheRecordedCopy(t *testing.T) {
	require.Equal(t, reflect.ValueOf(copyrecord.Run).Pointer(), reflect.ValueOf(defaultRecordedCopy).Pointer())
}
