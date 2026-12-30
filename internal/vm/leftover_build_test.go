package vm

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
)

func stubBuildCommands(t *testing.T, onBuild func() ([]byte, error)) *[]string {
	t.Helper()
	origStop, origShell, origCopy := stopLeftoverBuild, runShellExec, runCopy
	t.Cleanup(func() { stopLeftoverBuild, runShellExec, runCopy = origStop, origShell, origCopy })
	routeShellOutputToShellExec(t)
	steps := &[]string{}
	stopLeftoverBuild = func(_, dir string) error {
		*steps = append(*steps, "stop "+dir)
		return nil
	}
	runCopy = func(string, string) ([]byte, error) {
		*steps = append(*steps, "stage")
		return nil, nil
	}
	runShellExec = func(_ string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "nerdctl build"):
			*steps = append(*steps, "build")
			return onBuild()
		case strings.Contains(joined, " id -"):
			return []byte("1001\n"), nil
		}
		return nil, nil
	}
	return steps
}

func TestBuildImage_StopsALeftoverBuildFirst(t *testing.T) {
	cfg := testConfig(t)
	steps := stubBuildCommands(t, func() ([]byte, error) { return nil, nil })
	require.NoError(t, buildImage(testVMName, cfg))
	require.Equal(t, []string{"stop /tmp/bubble-agent", "stage", "build"}, *steps)

	*steps = nil
	stopLeftoverBuild = func(string, string) error { return errors.New("still running") }
	require.ErrorContains(t, buildImage(testVMName, cfg), "still running")
	require.Empty(t, *steps, "two builds must never write the same image")
}

func TestBuildImage_AnUnfinishedBuildMakesTheOldMarkerStale(t *testing.T) {
	cfg := testConfig(t)
	var buildErr error
	stubBuildCommands(t, func() ([]byte, error) { return nil, buildErr })
	isCurrent := func() bool {
		current, err := imageMarkerIsCurrent(testVMName, cfg)
		require.NoError(t, err)
		return current
	}
	require.NoError(t, buildImage(testVMName, cfg))
	require.True(t, isCurrent())

	changed := cfg
	changed.DockerfilePath = filepath.Join(t.TempDir(), "Dockerfile")
	require.NoError(t, os.WriteFile(changed.DockerfilePath, []byte("FROM debian\n"), 0o644))
	buildErr = &noAnswerError{limit: time.Minute}
	require.Error(t, buildImage(testVMName, changed))
	require.False(t, isCurrent(), "the abandoned build can still replace the image")

	buildErr = nil
	require.NoError(t, buildImage(testVMName, cfg))
	require.True(t, isCurrent())
}

func TestEnsureShellImage_WaitsForALiveBuildInsteadOfStoppingIt(t *testing.T) {
	shrinkWorkspaceLockTiming(t)
	cfg := testConfig(t)
	origExec, origBuild, origSink, origNotice := runShellExec, runBuildImage, warnSink, buildLockNotice
	t.Cleanup(func() {
		runShellExec, runBuildImage, warnSink, buildLockNotice = origExec, origBuild, origSink, origNotice
	})
	notices := &syncedBuffer{}
	warnSink, buildLockNotice = notices, 0

	release, waited, err := acquireBuildLock(cfg)
	require.NoError(t, err)
	require.False(t, waited)
	inspects := 0
	runShellExec = func(string, ...string) ([]byte, error) {
		inspects++
		if inspects == 1 {
			time.AfterFunc(200*time.Millisecond, release)
			return []byte("no such image"), fakeExitError(1)
		}
		return nil, nil
	}
	runBuildImage = func(string, config.Config) error {
		t.Error("the other command already built the image")
		return nil
	}
	require.NoError(t, ensureShellImage(testVMName, cfg))
	require.Equal(t, 2, inspects)
	require.Contains(t, notices.String(), "waiting for another bubble command that is building")
}

func TestAcquireBuildLock_GivesUp(t *testing.T) {
	shrinkWorkspaceLockTiming(t)
	cfg := testConfig(t)
	orig := buildLockTimeout
	t.Cleanup(func() { buildLockTimeout = orig })
	buildLockTimeout = 50 * time.Millisecond
	release, _, err := acquireBuildLock(cfg)
	require.NoError(t, err)
	defer release()
	_, _, err = acquireBuildLock(cfg)
	require.ErrorContains(t, err, "stop it and run this again")
}

func TestStopLeftoverBuildScriptStopsOnlyBuildsFromThatFolder(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs /proc")
	}
	dir := filepath.Join(t.TempDir(), "bubble-agent")
	script := filepath.Join(t.TempDir(), "nerdctl")
	require.NoError(t, os.WriteFile(script, []byte("while :; do sleep 0.05; done\n"), 0o755))
	start := func(args ...string) chan error {
		cmd := exec.Command("sh", append([]string{script}, args...)...)
		require.NoError(t, cmd.Start())
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		t.Cleanup(func() { _ = cmd.Process.Kill() })
		return done
	}
	mine := []chan error{
		start("build", "-t", "bubble-agent", dir),
		start("build", "-t", "bubble-agent", "-f", dir+"/Dockerfile.presets", dir),
		start("--addr=unix:///run/buildkit/buildkitd.sock", "build", "--local=context="+dir, "--local=dockerfile="+dir),
	}
	others := []chan error{
		start("build", "-t", "other", dir+"-2"),
		start("build", "--local=context="+dir+"-2"),
		start("run", "--rm", dir),
	}

	run := func() {
		out, err := exec.Command("sh", "-c", stopLeftoverBuildScript, "bubble-stop-build", dir).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	run()
	for _, build := range mine {
		select {
		case <-build:
		case <-time.After(10 * time.Second):
			t.Fatal("a leftover build is still running")
		}
	}
	for _, other := range others {
		select {
		case <-other:
			t.Fatal("a process that is not a build from this folder was stopped")
		default:
		}
	}
	run()
}
