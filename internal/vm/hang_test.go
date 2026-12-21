package vm

import (
	"bytes"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"bubble/internal/config"

	"github.com/stretchr/testify/require"
)

var realProbeVM = probeVM

func init() {
	probeVM = func(name string, args ...string) ([]byte, error) { return runShellExec(name, args...) }
}

const hangingLimactl = "sleep 20 &\nwait"

type syncedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func shrinkLimaTimeouts(t *testing.T) *syncedBuffer {
	t.Helper()
	limits := []*time.Duration{&defaultSubprocessTimeout, &limaQueryTimeout, &limaStartGrace, &vmAnswerTimeout, &vmAnswerNotice, &outputWaitDelay}
	for _, limit := range limits {
		orig := *limit
		t.Cleanup(func() { *limit = orig })
		*limit = 300 * time.Millisecond
	}
	vmAnswerNotice = 50 * time.Millisecond
	origSink, notices := warnSink, &syncedBuffer{}
	t.Cleanup(func() { warnSink = origSink })
	warnSink = notices
	return notices
}

func TestLimaCalls_EndWhenLimaHangs(t *testing.T) {
	cases := map[string]func() error{
		"shell":        func() error { _, err := runShellExec("vm0", "true"); return err },
		"shell output": func() error { _, _, err := runShellOutput("vm0", "true"); return err },
		"shell input":  func() error { _, err := runShellInput("vm0", []byte("x"), "true"); return err },
		"copy":         func() error { _, err := runCopy("a", "vm0:b"); return err },
		"create":       func() error { _, err := runCreate("vm0", []byte("x")); return err },
		"start":        func() error { _, err := runStart("vm0", "0s"); return err },
		"stop":         func() error { _, err := runStop("vm0"); return err },
		"delete":       func() error { _, err := runDestroy("vm0"); return err },
		"list":         func() error { _, err := runList("vm0"); return err },
		"list all":     func() error { _, err := runListAll(); return err },
		"export":       func() error { _, _, err := runExportContainer("vm0", "true"); return err },
	}
	shrinkLimaTimeouts(t)
	stageFakeLimactl(t, hangingLimactl)
	for name, call := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			started := time.Now()
			err := call()
			require.Less(t, time.Since(started), 5*time.Second)
			require.ErrorContains(t, err, "did not finish within 300ms")
		})
	}
}

func TestLimaCalls_SuccessSurvivesAChildThatKeepsTheOutputOpen(t *testing.T) {
	shrinkLimaTimeouts(t)
	defaultSubprocessTimeout = 10 * time.Second
	stageFakeLimactl(t, "echo done\nsleep 20 &")
	out, err := runShellExec("vm0", "true")
	require.NoError(t, err)
	require.Equal(t, "done\n", string(out))
}

func TestCheckSentinel_SaysHowToRecoverAStuckVM(t *testing.T) {
	stubbed := probeVM
	t.Cleanup(func() { probeVM = stubbed })
	probeVM = realProbeVM
	notices := shrinkLimaTimeouts(t)
	stageFakeLimactl(t, hangingLimactl)
	for _, name := range []string{"bubble-x", SharedVMName} {
		_, err := checkSentinel(name)
		require.ErrorIs(t, err, ErrVMNotAnswering)
		require.ErrorContains(t, err, "limactl stop --force "+name)
		require.NotContains(t, err.Error(), "bubble destroy")
		require.Contains(t, notices.String(), name+" has not answered")
	}
}

func TestCheckSentinel_ASlowVMIsNotAFailure(t *testing.T) {
	stubbed := probeVM
	t.Cleanup(func() { probeVM = stubbed })
	probeVM = realProbeVM
	notices := shrinkLimaTimeouts(t)
	vmAnswerTimeout = 10 * time.Second
	stageFakeLimactl(t, "sleep 0.5\necho present")
	ready, err := checkSentinel("bubble-x")
	require.NoError(t, err)
	require.True(t, ready)
	require.Contains(t, notices.String(), "still waiting")
}

func TestUnexpectedStateError_BrokenNamesTheRecovery(t *testing.T) {
	require.ErrorContains(t, unexpectedStateError("bubble-x", "Broken"), "limactl stop --force bubble-x")
	require.ErrorContains(t, unexpectedStateError(SharedVMName, "Broken"), "every project")
	require.NotContains(t, unexpectedStateError("bubble-x", "Paused").Error(), "stop --force")
}

func TestAcquireSharedLock_SaysItWaitsAndGivesUp(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	shrinkWorkspaceLockTiming(t)
	notices := shrinkLimaTimeouts(t)
	origTimeout, origNotice := sharedLockTimeout, sharedLockNotice
	t.Cleanup(func() { sharedLockTimeout, sharedLockNotice = origTimeout, origNotice })
	sharedLockTimeout, sharedLockNotice = 200*time.Millisecond, 20*time.Millisecond
	release, err := acquireSharedLock()
	require.NoError(t, err)
	_, err = acquireSharedLock()
	require.ErrorContains(t, err, "stop it and run this again")
	require.Contains(t, notices.String(), "waiting for another bubble command")
	release()
	again, err := acquireSharedLock()
	require.NoError(t, err)
	again()
	base, err := config.BaseDir()
	require.NoError(t, err)
	_, err = os.Stat(filepath.Join(base, "sandboxes", "shared", lockFileName))
	require.NoError(t, err)
}
