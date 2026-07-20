package vm

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
)

// testProjectDir is the fixed absProjectPath value used at every Ensure(...)
// call site in this file, keeping the third-argument threading mechanical
// and identical across every test.
const testProjectDir = "/tmp/bubble-vmtest-project"

// ensureTestConfig returns a real, temp-dir-backed config.Config with no
// image-built marker present, plus a cleanup that restores every
// overridable package-level var this test file touches.
func ensureTestConfig(t *testing.T) config.Config {
	t.Helper()
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	cfg, err := config.New("bubble-ensuretest-0000000000000000")
	require.NoError(t, err)
	return cfg
}

// restoreEnsureVars snapshots every overridable var Ensure touches so each
// test can restore them, even across state.go's runList.
func restoreEnsureVars(t *testing.T) {
	t.Helper()
	origList := runList
	origCreate := runCreate
	origStart := runStart
	origShell := runShellExec
	origCopy := runCopy
	t.Cleanup(func() {
		runList, runCreate, runStart, runShellExec, runCopy = origList, origCreate, origStart, origShell, origCopy
	})
}

// notFoundErr simulates limactl list's nonexistent-instance signal.
func notFoundErr() error {
	return &exec.ExitError{Stderr: []byte("unmatched instances")}
}

// alwaysSucceedShell simulates every guest-side runShellExec call
// succeeding. It returns "present\n" so checkSentinel's stdout-marker
// disambiguation (WR-04) reads the sentinel as present; the mkdir/build
// calls buildImage makes via runShellExec never inspect stdout content,
// so the same fixed output is safe to reuse for those calls too. The
// trailing `id -u`/`id -g` UID/GID discovery calls buildImage makes are a
// special case: they must return real digit content, since readRunUserIDs
// (T-04.1-02 fix) now rejects non-digit cached UID/GID values.
func alwaysSucceedShell(name string, args ...string) ([]byte, error) {
	if len(args) >= 3 && args[len(args)-3] == "id" && (args[len(args)-2] == "-u" || args[len(args)-2] == "-g") {
		return []byte("1001\n"), nil
	}
	return []byte("present\n"), nil
}
func alwaysSucceedCopy(src, dst string) ([]byte, error) { return nil, nil }

// TestEnsure_NonexistentCreatesAndStartsExactlyOnce covers VM-01: a
// nonexistent VM results in exactly one create call and one start call.
func TestEnsure_NonexistentCreatesAndStartsExactlyOnce(t *testing.T) {
	restoreEnsureVars(t)

	createCalls, startCalls := 0, 0
	runList = func(name string) ([]byte, error) { return nil, notFoundErr() }
	runCreate = func(name string, yamlDoc []byte) ([]byte, error) {
		createCalls++
		return nil, nil
	}
	runStart = func(name string, timeout string) ([]byte, error) {
		startCalls++
		require.Equal(t, createStartTimeout, timeout)
		return nil, nil
	}
	runShellExec = alwaysSucceedShell
	runCopy = alwaysSucceedCopy

	cfg := ensureTestConfig(t)
	err := Ensure("bubble-ensuretest-0000000000000000", cfg, testProjectDir)
	require.NoError(t, err)
	require.Equal(t, 1, createCalls)
	require.Equal(t, 1, startCalls)
}

// TestEnsure_RunningNeverCallsCreateOrStart covers the running-state
// no-op path.
func TestEnsure_RunningNeverCallsCreateOrStart(t *testing.T) {
	restoreEnsureVars(t)

	runList = func(name string) ([]byte, error) { return []byte(`{"name":"x","status":"Running"}`), nil }
	runCreate = func(name string, yamlDoc []byte) ([]byte, error) {
		t.Fatal("runCreate must never be called when state is running")
		return nil, nil
	}
	runStart = func(name string, timeout string) ([]byte, error) {
		t.Fatal("runStart must never be called when state is running")
		return nil, nil
	}
	runShellExec = alwaysSucceedShell
	runCopy = alwaysSucceedCopy

	cfg := ensureTestConfig(t)
	err := Ensure("bubble-ensuretest-0000000000000000", cfg, testProjectDir)
	require.NoError(t, err)
}

// TestEnsure_UnexpectedStateReturnsErrorBeforeAnySubprocessCall covers
// D-11 at the orchestrator level: an unrecognized status never triggers
// create/start/shell/build.
func TestEnsure_UnexpectedStateReturnsErrorBeforeAnySubprocessCall(t *testing.T) {
	restoreEnsureVars(t)

	runList = func(name string) ([]byte, error) { return []byte(`{"name":"x","status":"Broken"}`), nil }
	runCreate = func(name string, yamlDoc []byte) ([]byte, error) {
		t.Fatal("runCreate must never be called for stateUnexpected")
		return nil, nil
	}
	runStart = func(name string, timeout string) ([]byte, error) {
		t.Fatal("runStart must never be called for stateUnexpected")
		return nil, nil
	}
	runShellExec = func(name string, args ...string) ([]byte, error) {
		t.Fatal("runShellExec must never be called for stateUnexpected")
		return nil, nil
	}
	runCopy = func(src, dst string) ([]byte, error) {
		t.Fatal("runCopy must never be called for stateUnexpected")
		return nil, nil
	}

	cfg := ensureTestConfig(t)
	err := Ensure("bubble-ensuretest-0000000000000000", cfg, testProjectDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), "unexpected VM state")
	require.Contains(t, err.Error(), "Broken")
}

// TestEnsure_StoppedCallsStartOnlyNotCreate covers VM-02: a stopped VM
// calls runStart exactly once, never runCreate.
func TestEnsure_StoppedCallsStartOnlyNotCreate(t *testing.T) {
	restoreEnsureVars(t)

	startCalls := 0
	runList = func(name string) ([]byte, error) { return []byte(`{"name":"x","status":"Stopped"}`), nil }
	runCreate = func(name string, yamlDoc []byte) ([]byte, error) {
		t.Fatal("runCreate must never be called when state is stopped")
		return nil, nil
	}
	runStart = func(name string, timeout string) ([]byte, error) {
		startCalls++
		return nil, nil
	}
	runShellExec = alwaysSucceedShell
	runCopy = alwaysSucceedCopy

	cfg := ensureTestConfig(t)
	err := Ensure("bubble-ensuretest-0000000000000000", cfg, testProjectDir)
	require.NoError(t, err)
	require.Equal(t, 1, startCalls)
}

// TestEnsure_SentinelAbsentReturnsRecoveryHintAndNeverBuildsImage covers
// D-09: an absent sentinel (simulated via the guest-side check's "absent"
// stdout marker, WR-04) returns a recovery-hint error containing the
// sandbox name and "limactl delete <name>", and never calls buildImage
// (verified by leaving the image-built marker absent and never
// triggering runCopy, which buildImage would call).
func TestEnsure_SentinelAbsentReturnsRecoveryHintAndNeverBuildsImage(t *testing.T) {
	restoreEnsureVars(t)

	name := "bubble-ensuretest-0000000000000000"
	runList = func(n string) ([]byte, error) { return []byte(`{"name":"x","status":"Running"}`), nil }
	runShellExec = func(n string, args ...string) ([]byte, error) {
		return []byte("absent\n"), nil
	}
	runCopy = func(src, dst string) ([]byte, error) {
		t.Fatal("runCopy (part of buildImage) must never be called when the sentinel is absent")
		return nil, nil
	}

	cfg := ensureTestConfig(t)
	err := Ensure(name, cfg, testProjectDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), name)
	require.Contains(t, err.Error(), "limactl delete "+name)
}

// TestEnsure_ImageMarkerPresentSkipsBuildImage covers the image-built
// no-op path: with a real temp-dir-backed cfg.SandboxDir and a
// pre-created marker file, Ensure never calls buildImage (verified via
// runCopy never being invoked) and returns nil.
func TestEnsure_ImageMarkerPresentSkipsBuildImage(t *testing.T) {
	restoreEnsureVars(t)

	name := "bubble-ensuretest-0000000000000000"
	runList = func(n string) ([]byte, error) { return []byte(`{"name":"x","status":"Running"}`), nil }
	runShellExec = alwaysSucceedShell
	runCopy = func(src, dst string) ([]byte, error) {
		t.Fatal("runCopy (part of buildImage) must never be called when the image-built marker is present")
		return nil, nil
	}

	cfg := ensureTestConfig(t)
	require.NoError(t, os.MkdirAll(cfg.SandboxDir, 0o755))
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(imageMarkerVersion+"\n2026-01-01T00:00:00Z\n"), 0o644))
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))

	err := Ensure(name, cfg, testProjectDir)
	require.NoError(t, err)
}

// TestEnsure_CreateFailureWrapped covers runCreate failure surfacing.
func TestEnsure_CreateFailureWrapped(t *testing.T) {
	restoreEnsureVars(t)

	runList = func(name string) ([]byte, error) { return nil, notFoundErr() }
	runCreate = func(name string, yamlDoc []byte) ([]byte, error) {
		return nil, errors.New("create boom")
	}
	runStart = func(name string, timeout string) ([]byte, error) {
		t.Fatal("runStart must never be called after a create failure")
		return nil, nil
	}

	cfg := ensureTestConfig(t)
	err := Ensure("bubble-ensuretest-0000000000000000", cfg, testProjectDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to create VM")
}

// TestEnsure_StartFailureWrapped covers runStart failure surfacing.
func TestEnsure_StartFailureWrapped(t *testing.T) {
	restoreEnsureVars(t)

	runList = func(name string) ([]byte, error) { return nil, notFoundErr() }
	runCreate = func(name string, yamlDoc []byte) ([]byte, error) { return nil, nil }
	runStart = func(name string, timeout string) ([]byte, error) {
		return nil, errors.New("start boom")
	}

	cfg := ensureTestConfig(t)
	err := Ensure("bubble-ensuretest-0000000000000000", cfg, testProjectDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to start VM")
}

// TestEnsure_StoppedUsesResumeTimeoutNotCreateTimeout covers VM-02: a
// stopped VM's resume call uses resumeStartTimeout (not createStartTimeout)
// as runStart's second argument, and never calls runCreate.
func TestEnsure_StoppedUsesResumeTimeoutNotCreateTimeout(t *testing.T) {
	restoreEnsureVars(t)

	startCalls := 0
	runList = func(name string) ([]byte, error) { return []byte(`{"name":"x","status":"Stopped"}`), nil }
	runCreate = func(name string, yamlDoc []byte) ([]byte, error) {
		t.Fatal("runCreate must never be called when resuming a stopped VM")
		return nil, nil
	}
	runStart = func(name string, timeout string) ([]byte, error) {
		startCalls++
		require.Equal(t, resumeStartTimeout, timeout)
		return nil, nil
	}
	runShellExec = alwaysSucceedShell
	runCopy = alwaysSucceedCopy

	cfg := ensureTestConfig(t)
	err := Ensure("bubble-ensuretest-0000000000000000", cfg, testProjectDir)
	require.NoError(t, err)
	require.Equal(t, 1, startCalls)
}

// TestEnsure_StoppedStartFailureNeverProceedsToSentinelCheck covers the
// resume-failure path: a failed runStart on the stateStopped branch
// returns immediately via subprocess.WrapExitError and never falls through
// to the sentinel check.
func TestEnsure_StoppedStartFailureNeverProceedsToSentinelCheck(t *testing.T) {
	restoreEnsureVars(t)

	runList = func(name string) ([]byte, error) { return []byte(`{"name":"x","status":"Stopped"}`), nil }
	runCreate = func(name string, yamlDoc []byte) ([]byte, error) {
		t.Fatal("runCreate must never be called when resuming a stopped VM")
		return nil, nil
	}
	runStart = func(name string, timeout string) ([]byte, error) {
		return nil, errors.New("resume boom")
	}
	runShellExec = func(name string, args ...string) ([]byte, error) {
		t.Fatal("runShellExec (sentinel check) must never be called after a failed resume")
		return nil, nil
	}

	cfg := ensureTestConfig(t)
	err := Ensure("bubble-ensuretest-0000000000000000", cfg, testProjectDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to start VM")
}

// TestEnsure_StoppedIdempotentResumeSkipsProvisioningAndBuild covers
// idempotent resume: a Stopped VM that starts successfully, has its
// sentinel present, and already has its image-built marker on disk (a
// real, temp-dir-backed cfg.SandboxDir) returns nil without calling
// buildImage (verified via runCopy never being invoked) -- proving
// idempotent resume never re-provisions or rebuilds the image.
func TestEnsure_StoppedIdempotentResumeSkipsProvisioningAndBuild(t *testing.T) {
	restoreEnsureVars(t)

	name := "bubble-ensuretest-0000000000000000"
	runList = func(n string) ([]byte, error) { return []byte(`{"name":"x","status":"Stopped"}`), nil }
	runCreate = func(n string, yamlDoc []byte) ([]byte, error) {
		t.Fatal("runCreate must never be called when resuming a stopped VM")
		return nil, nil
	}
	runStart = func(n string, timeout string) ([]byte, error) { return nil, nil }
	runShellExec = alwaysSucceedShell
	runCopy = func(src, dst string) ([]byte, error) {
		t.Fatal("runCopy (part of buildImage) must never be called on an idempotent resume")
		return nil, nil
	}

	cfg := ensureTestConfig(t)
	require.NoError(t, os.MkdirAll(cfg.SandboxDir, 0o755))
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(imageMarkerVersion+"\n2026-01-01T00:00:00Z\n"), 0o644))
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))

	err := Ensure(name, cfg, testProjectDir)
	require.NoError(t, err)
}

// TestResumeStartTimeoutIsShorterThanCreateStartTimeout confirms the two
// timeout constants are genuinely distinct (not accidentally equal), as
// parsed time.Duration values -- resumeStartTimeout must be strictly
// shorter than createStartTimeout.
func TestResumeStartTimeoutIsShorterThanCreateStartTimeout(t *testing.T) {
	resumeDur, err := time.ParseDuration(resumeStartTimeout)
	require.NoError(t, err)
	createDur, err := time.ParseDuration(createStartTimeout)
	require.NoError(t, err)
	require.Less(t, resumeDur, createDur)
}

// TestEnsure_StoppedWithAbsentSentinelYieldsRecoveryHint covers D-09 on
// the resume path: a Stopped VM that starts successfully but whose
// sentinel is absent (the interrupted-earlier-run scenario) returns the
// exact recovery-hint error -- containing the sandbox name and the exact
// substring "limactl delete " immediately followed by that name -- and
// never calls buildImage.
func TestEnsure_StoppedWithAbsentSentinelYieldsRecoveryHint(t *testing.T) {
	restoreEnsureVars(t)

	name := "bubble-ensuretest-0000000000000000"
	runList = func(n string) ([]byte, error) { return []byte(`{"name":"x","status":"Stopped"}`), nil }
	runStart = func(n string, timeout string) ([]byte, error) { return nil, nil }
	runShellExec = func(n string, args ...string) ([]byte, error) {
		if len(args) >= 2 && args[0] == "sh" && args[1] == "-c" {
			return []byte("absent\n"), nil
		}
		t.Fatalf("unexpected runShellExec call with args %v", args)
		return nil, nil
	}
	runCopy = func(src, dst string) ([]byte, error) {
		t.Fatal("runCopy (part of buildImage) must never be called when the sentinel is absent")
		return nil, nil
	}

	cfg := ensureTestConfig(t)
	err := Ensure(name, cfg, testProjectDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), name)
	require.Contains(t, err.Error(), "limactl delete "+name)
}

// TestEnsure_RunningWithAbsentSentinelYieldsRecoveryHint proves the D-09
// recovery hint fires regardless of whether the VM had to be resumed or
// was already Running -- no runStart call is expected at all.
func TestEnsure_RunningWithAbsentSentinelYieldsRecoveryHint(t *testing.T) {
	restoreEnsureVars(t)

	name := "bubble-ensuretest-0000000000000000"
	runList = func(n string) ([]byte, error) { return []byte(`{"name":"x","status":"Running"}`), nil }
	runStart = func(n string, timeout string) ([]byte, error) {
		t.Fatal("runStart must never be called when state is already Running")
		return nil, nil
	}
	runShellExec = func(n string, args ...string) ([]byte, error) {
		if len(args) >= 2 && args[0] == "sh" && args[1] == "-c" {
			return []byte("absent\n"), nil
		}
		t.Fatalf("unexpected runShellExec call with args %v", args)
		return nil, nil
	}
	runCopy = func(src, dst string) ([]byte, error) {
		t.Fatal("runCopy (part of buildImage) must never be called when the sentinel is absent")
		return nil, nil
	}

	cfg := ensureTestConfig(t)
	err := Ensure(name, cfg, testProjectDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), name)
	require.Contains(t, err.Error(), "limactl delete "+name)
}

// assertNoDeleteArg fails the test immediately if any of the given string
// arguments contains the literal substring "delete" -- used by
// TestEnsure_NeverIssuesDeleteSubprocessCall to prove Ensure itself never
// issues a delete subprocess call under any exercised state combination.
func assertNoDeleteArg(t *testing.T, label string, args ...string) {
	t.Helper()
	for _, a := range args {
		if strings.Contains(a, "delete") {
			t.Fatalf("%s must never receive a 'delete' argument, got %v", label, args)
		}
	}
}

// TestEnsure_NeverIssuesDeleteSubprocessCall is a table-driven test
// iterating over four state combinations -- nonexistent-with-a-following-
// absent-sentinel, stopped-with-absent-sentinel, running-with-absent-
// sentinel, and the unexpected-status case -- with every subprocess
// override wrapped in assertNoDeleteArg, then asserts Ensure still returns
// an error in every case (D-09/D-10: the recovery hint is presentation-
// only, never an actual delete subprocess call).
func TestEnsure_NeverIssuesDeleteSubprocessCall(t *testing.T) {
	cases := []struct {
		name       string
		listOutput string
		listErr    error
	}{
		{name: "nonexistent-with-absent-sentinel", listErr: notFoundErr()},
		{name: "stopped-with-absent-sentinel", listOutput: `{"name":"x","status":"Stopped"}`},
		{name: "running-with-absent-sentinel", listOutput: `{"name":"x","status":"Running"}`},
		{name: "unexpected-status", listOutput: `{"name":"x","status":"Broken"}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			restoreEnsureVars(t)

			name := "bubble-ensuretest-0000000000000000"
			tc := tc
			runList = func(n string) ([]byte, error) {
				if tc.listErr != nil {
					return nil, tc.listErr
				}
				return []byte(tc.listOutput), nil
			}
			runCreate = func(n string, yamlDoc []byte) ([]byte, error) {
				assertNoDeleteArg(t, "runCreate", n, string(yamlDoc))
				return nil, nil
			}
			runStart = func(n string, timeout string) ([]byte, error) {
				assertNoDeleteArg(t, "runStart", n, timeout)
				return nil, nil
			}
			runShellExec = func(n string, args ...string) ([]byte, error) {
				assertNoDeleteArg(t, "runShellExec", append([]string{n}, args...)...)
				return nil, fakeExitError(1)
			}
			runCopy = func(src, dst string) ([]byte, error) {
				assertNoDeleteArg(t, "runCopy", src, dst)
				return nil, nil
			}

			cfg := ensureTestConfig(t)
			err := Ensure(name, cfg, testProjectDir)
			require.Error(t, err)
		})
	}
}

// TestEnsure_NonexistentCreatesOutputDirBeforeCreate covers T-04-02/the
// Task 1 os.MkdirAll addition: a successful Ensure() call on the
// stateNonexistent branch results in cfg.OutputDir() existing on disk.
func TestEnsure_NonexistentCreatesOutputDirBeforeCreate(t *testing.T) {
	restoreEnsureVars(t)

	runList = func(name string) ([]byte, error) { return nil, notFoundErr() }
	runCreate = func(name string, yamlDoc []byte) ([]byte, error) { return nil, nil }
	runStart = func(name string, timeout string) ([]byte, error) { return nil, nil }
	runShellExec = alwaysSucceedShell
	runCopy = alwaysSucceedCopy

	cfg := ensureTestConfig(t)
	err := Ensure("bubble-ensuretest-0000000000000000", cfg, testProjectDir)
	require.NoError(t, err)

	_, statErr := os.Stat(cfg.OutputDir())
	require.NoError(t, statErr, "cfg.OutputDir() must exist on disk after a successful Ensure() call on the stateNonexistent branch")
}

// TestEnsure_NonexistentCreatesOutputDirWorldWritable proves cfg.OutputDir()
// is created 0o777 (Chmod'd explicitly to bypass the host process's umask,
// not just MkdirAll'd), so the export container's non-root
// --user cfg.ContainerdUser process can write /export/changes.patch — the
// directory's ownership can't be corrected later via a guest-side chown,
// since Lima's writable virtiofs output mount rejects chown from the guest
// (confirmed live: even `sudo chown` inside the guest fails with "Operation
// not permitted" against a virtiofs-shared host path), and the sandbox
// user's UID isn't known yet at directory-creation time (D-02's discovery
// happens later, after the image is built).
func TestEnsure_NonexistentCreatesOutputDirWorldWritable(t *testing.T) {
	restoreEnsureVars(t)

	runList = func(name string) ([]byte, error) { return nil, notFoundErr() }
	runCreate = func(name string, yamlDoc []byte) ([]byte, error) { return nil, nil }
	runStart = func(name string, timeout string) ([]byte, error) { return nil, nil }
	runShellExec = alwaysSucceedShell
	runCopy = alwaysSucceedCopy

	origUmask := syscall.Umask(0o022)
	t.Cleanup(func() { syscall.Umask(origUmask) })

	cfg := ensureTestConfig(t)
	err := Ensure("bubble-ensuretest-0000000000000000", cfg, testProjectDir)
	require.NoError(t, err)

	info, statErr := os.Stat(cfg.OutputDir())
	require.NoError(t, statErr)
	require.Equal(t, os.FileMode(0o777), info.Mode().Perm(), "cfg.OutputDir() must be 0o777 even under a restrictive umask")
}

// TestEnsureExisting_NonexistentReturnsNoAutoCreateErrorAndNeverCreates
// covers the entire point of EnsureExisting: a nonexistent VM returns a
// clear "run `bubble shell` first" error and never calls runCreate,
// runStart, or os.MkdirAll(cfg.OutputDir()).
func TestEnsureExisting_NonexistentReturnsNoAutoCreateErrorAndNeverCreates(t *testing.T) {
	restoreEnsureVars(t)

	runList = func(name string) ([]byte, error) { return nil, notFoundErr() }
	runCreate = func(name string, yamlDoc []byte) ([]byte, error) {
		t.Fatal("runCreate must never be called by EnsureExisting")
		return nil, nil
	}
	runStart = func(name string, timeout string) ([]byte, error) {
		t.Fatal("runStart must never be called by EnsureExisting for a nonexistent VM")
		return nil, nil
	}
	runShellExec = func(name string, args ...string) ([]byte, error) {
		t.Fatal("runShellExec must never be called by EnsureExisting for a nonexistent VM")
		return nil, nil
	}
	runCopy = func(src, dst string) ([]byte, error) {
		t.Fatal("runCopy must never be called by EnsureExisting for a nonexistent VM")
		return nil, nil
	}

	cfg := ensureTestConfig(t)
	err := EnsureExisting("bubble-ensuretest-0000000000000000", cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "bubble shell` first")

	_, statErr := os.Stat(cfg.OutputDir())
	require.Error(t, statErr)
	require.True(t, os.IsNotExist(statErr), "EnsureExisting must never create cfg.OutputDir() for a nonexistent VM")
}

// TestEnsureExisting_UnexpectedStateReturnsUnexpectedStateError covers the
// unexpected-status branch: EnsureExisting returns the same
// unexpectedStateError text Ensure already returns.
func TestEnsureExisting_UnexpectedStateReturnsUnexpectedStateError(t *testing.T) {
	restoreEnsureVars(t)

	runList = func(name string) ([]byte, error) { return []byte(`{"name":"x","status":"Broken"}`), nil }
	runCreate = func(name string, yamlDoc []byte) ([]byte, error) {
		t.Fatal("runCreate must never be called for stateUnexpected")
		return nil, nil
	}
	runStart = func(name string, timeout string) ([]byte, error) {
		t.Fatal("runStart must never be called for stateUnexpected")
		return nil, nil
	}

	cfg := ensureTestConfig(t)
	err := EnsureExisting("bubble-ensuretest-0000000000000000", cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "unexpected VM state")
	require.Contains(t, err.Error(), "Broken")
}

// TestEnsureExisting_StoppedCallsStartOnlyWithResumeTimeout covers the
// stateStopped branch: EnsureExisting calls runStart exactly once with
// resumeStartTimeout (never createStartTimeout), and never calls runCreate.
func TestEnsureExisting_StoppedCallsStartOnlyWithResumeTimeout(t *testing.T) {
	restoreEnsureVars(t)

	startCalls := 0
	runList = func(name string) ([]byte, error) { return []byte(`{"name":"x","status":"Stopped"}`), nil }
	runCreate = func(name string, yamlDoc []byte) ([]byte, error) {
		t.Fatal("runCreate must never be called when resuming a stopped VM")
		return nil, nil
	}
	runStart = func(name string, timeout string) ([]byte, error) {
		startCalls++
		require.Equal(t, resumeStartTimeout, timeout)
		return nil, nil
	}
	runShellExec = alwaysSucceedShell
	runCopy = alwaysSucceedCopy

	cfg := ensureTestConfig(t)
	err := EnsureExisting("bubble-ensuretest-0000000000000000", cfg)
	require.NoError(t, err)
	require.Equal(t, 1, startCalls)
}

// TestEnsureExisting_RunningWithImageMarkerPresentSkipsStartAndBuild
// covers the stateRunning no-op path with a real temp-dir-backed
// cfg.SandboxDir and a pre-created image-built marker: EnsureExisting
// calls neither runStart nor runCopy (buildImage), and returns nil.
func TestEnsureExisting_RunningWithImageMarkerPresentSkipsStartAndBuild(t *testing.T) {
	restoreEnsureVars(t)

	name := "bubble-ensuretest-0000000000000000"
	runList = func(n string) ([]byte, error) { return []byte(`{"name":"x","status":"Running"}`), nil }
	runStart = func(n string, timeout string) ([]byte, error) {
		t.Fatal("runStart must never be called when state is already Running")
		return nil, nil
	}
	runShellExec = alwaysSucceedShell
	runCopy = func(src, dst string) ([]byte, error) {
		t.Fatal("runCopy (part of buildImage) must never be called when the image-built marker is present")
		return nil, nil
	}

	cfg := ensureTestConfig(t)
	require.NoError(t, os.MkdirAll(cfg.SandboxDir, 0o755))
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(imageMarkerVersion+"\n2026-01-01T00:00:00Z\n"), 0o644))
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))

	err := EnsureExisting(name, cfg)
	require.NoError(t, err)
}

// TestEnsureCredentialPaths_CalledUnconditionallyEvenWhenImageMarkerCurrent
// proves ensureCredentialPaths runs on every successful EnsureExisting
// invocation, not merely when a rebuild just happened: a "sudo", "sh", "-c"
// shaped call appears in a captured runShellExec call log even though
// buildImage (verified via runCopy never being invoked) was never called.
func TestEnsureCredentialPaths_CalledUnconditionallyEvenWhenImageMarkerCurrent(t *testing.T) {
	restoreEnsureVars(t)

	name := "bubble-ensuretest-0000000000000000"
	var calls [][]string
	runList = func(n string) ([]byte, error) { return []byte(`{"name":"x","status":"Running"}`), nil }
	runStart = func(n string, timeout string) ([]byte, error) {
		t.Fatal("runStart must never be called when state is already Running")
		return nil, nil
	}
	runShellExec = func(n string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{}, args...))
		return []byte("present\n"), nil
	}
	runCopy = func(src, dst string) ([]byte, error) {
		t.Fatal("runCopy (part of buildImage) must never be called when the image-built marker is present")
		return nil, nil
	}

	cfg := ensureTestConfig(t)
	require.NoError(t, os.MkdirAll(cfg.SandboxDir, 0o755))
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(imageMarkerVersion+"\n2026-01-01T00:00:00Z\n"), 0o644))
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))

	err := EnsureExisting(name, cfg)
	require.NoError(t, err)

	found := false
	for _, call := range calls {
		if len(call) >= 3 && call[0] == "sudo" && call[1] == "sh" && call[2] == "-c" {
			found = true
			break
		}
	}
	require.True(t, found, "expected a \"sudo\", \"sh\", \"-c\"-shaped runShellExec call for ensureCredentialPaths, got calls %v", calls)
}

// TestEnsureCredentialPaths_UsesCachedUIDGIDInChownTarget captures the
// script argument passed to runShellExec and asserts it contains the
// %q-quoted chown -R "1001:1001" given a seeded "1001:1001\n" cache file
// (T-04.1-07 fix: the uid:gid token is shell-quoted, not interpolated raw).
func TestEnsureCredentialPaths_UsesCachedUIDGIDInChownTarget(t *testing.T) {
	restoreEnsureVars(t)

	name := "bubble-ensuretest-0000000000000000"
	var script string
	runList = func(n string) ([]byte, error) { return []byte(`{"name":"x","status":"Running"}`), nil }
	runShellExec = func(n string, args ...string) ([]byte, error) {
		if len(args) >= 3 && args[0] == "sudo" && args[1] == "sh" && args[2] == "-c" {
			script = args[3]
		}
		return []byte("present\n"), nil
	}
	runCopy = func(src, dst string) ([]byte, error) {
		t.Fatal("runCopy (part of buildImage) must never be called when the image-built marker is present")
		return nil, nil
	}

	cfg := ensureTestConfig(t)
	require.NoError(t, os.MkdirAll(cfg.SandboxDir, 0o755))
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(imageMarkerVersion+"\n2026-01-01T00:00:00Z\n"), 0o644))
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))

	err := EnsureExisting(name, cfg)
	require.NoError(t, err)
	require.Contains(t, script, `chown -R "1001:1001"`)
}

// TestEnsureCredentialPaths_ReadRunUserIDsFailurePropagates proves that
// when the UID/GID cache file is absent (readRunUserIDs fails),
// EnsureExisting propagates a clear error rather than proceeding to chown
// with an empty or garbage UID/GID.
func TestEnsureCredentialPaths_ReadRunUserIDsFailurePropagates(t *testing.T) {
	restoreEnsureVars(t)

	name := "bubble-ensuretest-0000000000000000"
	runList = func(n string) ([]byte, error) { return []byte(`{"name":"x","status":"Running"}`), nil }
	runShellExec = alwaysSucceedShell
	runCopy = func(src, dst string) ([]byte, error) {
		t.Fatal("runCopy (part of buildImage) must never be called when the image-built marker is present")
		return nil, nil
	}

	cfg := ensureTestConfig(t)
	require.NoError(t, os.MkdirAll(cfg.SandboxDir, 0o755))
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(imageMarkerVersion+"\n2026-01-01T00:00:00Z\n"), 0o644))
	// Deliberately no RunUserIDsCachePath() file seeded.

	err := EnsureExisting(name, cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "could not read cached sandbox user UID/GID")
}

// TestEnsureExisting_RunningWithAbsentSentinelYieldsRecoveryHint covers
// the shared ensureRunningAndReady tail: EnsureExisting on a running VM
// with an absent sentinel returns the same recoveryHintError text Ensure
// already returns.
func TestEnsureExisting_RunningWithAbsentSentinelYieldsRecoveryHint(t *testing.T) {
	restoreEnsureVars(t)

	name := "bubble-ensuretest-0000000000000000"
	runList = func(n string) ([]byte, error) { return []byte(`{"name":"x","status":"Running"}`), nil }
	runShellExec = func(n string, args ...string) ([]byte, error) {
		return []byte("absent\n"), nil
	}
	runCopy = func(src, dst string) ([]byte, error) {
		t.Fatal("runCopy (part of buildImage) must never be called when the sentinel is absent")
		return nil, nil
	}

	cfg := ensureTestConfig(t)
	err := EnsureExisting(name, cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), name)
	require.Contains(t, err.Error(), "limactl delete "+name)
}

// fakeExitError builds an *exec.ExitError with the given exit code by
// actually running a subprocess that exits with that code — the exec
// package does not expose a public constructor for ExitError, so this is
// the standard hermetic way to fabricate one in tests.
func fakeExitError(code int) *exec.ExitError {
	cmd := exec.Command("sh", "-c", "exit "+strconv.Itoa(code))
	err := cmd.Run()
	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		panic("expected *exec.ExitError from a deliberately failing subprocess")
	}
	return exitErr
}
