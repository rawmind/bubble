package vm

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
)

func TestSyncDirStopsALeftoverCopyBeforeItPushes(t *testing.T) {
	origStop, origPush, origExec := stopLeftoverCopy, runRsyncPush, runShellExec
	t.Cleanup(func() { stopLeftoverCopy, runRsyncPush, runShellExec = origStop, origPush, origExec })
	cfg := syncWorkspaceTestConfig(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	limaDir := filepath.Join(home, ".lima", cfg.Name)
	require.NoError(t, os.MkdirAll(limaDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(limaDir, "ssh.config"), nil, 0o644))
	var steps []string
	var stopErr error
	stopLeftoverCopy = func(_, dest string) error {
		steps = append(steps, "stop "+dest)
		return stopErr
	}
	runShellExec = func(string, ...string) ([]byte, error) { return nil, nil }
	runRsyncPush = func(...string) ([]byte, error) {
		steps = append(steps, "push")
		return nil, nil
	}
	copyIn := func() error {
		return syncDir(lockFor(cfg), cfg.Name, cfg, t.TempDir(), "/dest", config.CopyRecordKey(""))
	}

	require.NoError(t, copyIn())
	require.Equal(t, []string{"stop /dest", "push"}, steps)

	steps, stopErr = nil, errors.New("still running")
	require.ErrorContains(t, copyIn(), "still running")
	require.Equal(t, []string{"stop /dest"}, steps, "two copies must never write to one folder")
}

func TestThePushKeepsTheTargetFolderOnTheServerCommandLine(t *testing.T) {
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "rsync"), []byte("#!/bin/sh\nprintf %s \"$RSYNC_PROTECT_ARGS\"\n"), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("RSYNC_PROTECT_ARGS", "1")
	out, err := runRsyncPush("-a")
	require.NoError(t, err)
	require.Equal(t, "0", string(out))
}

func TestStopLeftoverCopyScriptStopsOnlyCopiesIntoThatFolder(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs /proc")
	}
	script := filepath.Join(t.TempDir(), "rsync")
	require.NoError(t, os.WriteFile(script, []byte("while :; do sleep 0.05; done\n"), 0o755))
	start := func(args ...string) chan error {
		cmd := exec.Command("sh", append([]string{script}, args...)...)
		require.NoError(t, cmd.Start())
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		t.Cleanup(func() { _ = cmd.Process.Kill() })
		return done
	}
	mine := start("--server", "-r", ".", "/home/me/work space/")
	others := []chan error{
		start("--server", "-r", ".", "/home/me/work space/api/"),
		start("--server", "-r", ".", "/home/me/work"),
		start("--server-x", "-r", ".", "/home/me/work space/"),
	}

	run := func() {
		out, err := exec.Command("sh", "-c", stopLeftoverCopyScript, "bubble-stop-copy", "/home/me/work space").CombinedOutput()
		require.NoError(t, err, string(out))
	}
	run()
	select {
	case <-mine:
	case <-time.After(10 * time.Second):
		t.Fatal("the leftover copy is still running")
	}
	for _, other := range others {
		select {
		case <-other:
			t.Fatal("a process that is not a copy into this folder was stopped")
		default:
		}
	}
	run()
}
