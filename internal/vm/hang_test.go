package vm

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

const stuckStartLimactl = `case "$1" in
start) echo "step 4 of 8"; sleep 20 & wait ;;
shell) %s ;;
esac`

func shrinkStartTiming(t *testing.T) *syncedBuffer {
	t.Helper()
	notices := shrinkLimaTimeouts(t)
	limits := map[*time.Duration]time.Duration{
		&startPatience:     200 * time.Millisecond,
		&startCheckEvery:   50 * time.Millisecond,
		&startCheckTimeout: 3 * time.Second,
		&startReadyGrace:   200 * time.Millisecond,
		&limaStartGrace:    10 * time.Second,
	}
	for limit, short := range limits {
		orig := *limit
		t.Cleanup(func() { *limit = orig })
		*limit = short
	}
	return notices
}

func TestRunStart_GoesOnWhenLimaIsStuckButTheVMIsReady(t *testing.T) {
	notices := shrinkStartTiming(t)
	stageFakeLimactl(t, fmt.Sprintf(stuckStartLimactl, "echo ready"))
	started := time.Now()
	out, err := runStart("vm0", "0s")
	require.NoError(t, err)
	require.Contains(t, string(out), "step 4 of 8")
	require.Less(t, time.Since(started), 8*time.Second)
	require.Contains(t, notices.String(), "the VM is ready, so bubble goes on")
}

func TestRunStart_KeepsWaitingForAVMThatIsNotReady(t *testing.T) {
	for name, answer := range map[string]string{"unreachable": "exit 255", "not set up yet": "true"} {
		t.Run(name, func(t *testing.T) {
			notices := shrinkStartTiming(t)
			limaStartGrace = 2 * time.Second
			stageFakeLimactl(t, fmt.Sprintf(stuckStartLimactl, answer))
			_, err := runStart("vm0", "0s")
			require.ErrorContains(t, err, "did not start within 2s")
			require.ErrorContains(t, err, "limactl stop --force vm0")
			require.Equal(t, 1, strings.Count(notices.String(), "still waiting for sandbox VM vm0"))
			require.NotContains(t, notices.String(), "bubble goes on")
		})
	}
}

func TestRunStart_AFailedStartIsNotHidden(t *testing.T) {
	shrinkStartTiming(t)
	stageFakeLimactl(t, `case "$1" in
start) sleep 0.3; echo broken; exit 1 ;;
shell) echo ready ;;
esac`)
	startReadyGrace = 5 * time.Second
	out, err := runStart("vm0", "0s")
	require.Error(t, err)
	require.Contains(t, string(out), "broken")
}

func TestRunStart_GoesOnAlthoughLimaKeepsLogging(t *testing.T) {
	notices := shrinkStartTiming(t)
	stageFakeLimactl(t, `case "$1" in
start) while :; do echo "Time sync: guest clock adjusted"; sleep 0.1; done ;;
shell) echo ready ;;
esac`)
	started := time.Now()
	_, err := runStart("vm0", "0s")
	require.NoError(t, err)
	require.Less(t, time.Since(started), 8*time.Second)
	require.Contains(t, notices.String(), "the VM is ready, so bubble goes on")
}
