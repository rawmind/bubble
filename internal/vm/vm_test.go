package vm

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/logging"
)

const testProjectDir = "/tmp/bubble-vmtest-project"

func ensureTestConfig(t *testing.T) config.Config {
	t.Helper()
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	cfg, err := config.New("bubble-ensuretest-0000000000000000")
	require.NoError(t, err)
	return cfg
}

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

func notFoundErr() error {
	return &exec.ExitError{Stderr: []byte("unmatched instances")}
}

func alwaysSucceedShell(name string, args ...string) ([]byte, error) {
	if len(args) >= 3 && args[len(args)-3] == "id" && (args[len(args)-2] == "-u" || args[len(args)-2] == "-g") {
		return []byte("1001\n"), nil
	}
	return []byte("present\n"), nil
}
func alwaysSucceedCopy(src, dst string) ([]byte, error) { return nil, nil }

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
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(imageSourceHash(bubbleAgentDockerfile, cfg.ContainerdUser, extractBaseImageRef(bubbleAgentDockerfile))+"\n2026-01-01T00:00:00Z\n"), 0o644))
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))

	err := Ensure(name, cfg, testProjectDir)
	require.NoError(t, err)
}

func TestEnsure_SourceHashMismatchTriggersRebuild(t *testing.T) {
	restoreEnsureVars(t)

	name := "bubble-ensuretest-0000000000000000"
	runList = func(n string) ([]byte, error) { return []byte(`{"name":"x","status":"Running"}`), nil }

	buildFired := false
	runShellExec = func(n string, args ...string) ([]byte, error) {
		if len(args) >= 3 && args[0] == "sudo" && args[1] == "nerdctl" && args[2] == "build" {
			buildFired = true
		}
		return alwaysSucceedShell(n, args...)
	}
	runCopy = func(src, dst string) ([]byte, error) {
		buildFired = true
		return nil, nil
	}

	cfg := ensureTestConfig(t)
	require.NoError(t, os.MkdirAll(cfg.SandboxDir, 0o755))
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte("stale-hash\n2026-01-01T00:00:00Z\n"), 0o644))

	err := Ensure(name, cfg, testProjectDir)
	require.NoError(t, err)
	require.True(t, buildFired, "a stale source-hash marker must trigger buildImage (runCopy / nerdctl build)")
}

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
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(imageSourceHash(bubbleAgentDockerfile, cfg.ContainerdUser, extractBaseImageRef(bubbleAgentDockerfile))+"\n2026-01-01T00:00:00Z\n"), 0o644))
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))

	err := Ensure(name, cfg, testProjectDir)
	require.NoError(t, err)
}

func TestResumeStartTimeoutIsShorterThanCreateStartTimeout(t *testing.T) {
	resumeDur, err := time.ParseDuration(resumeStartTimeout)
	require.NoError(t, err)
	createDur, err := time.ParseDuration(createStartTimeout)
	require.NoError(t, err)
	require.Less(t, resumeDur, createDur)
}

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

func assertNoDeleteArg(t *testing.T, label string, args ...string) {
	t.Helper()
	for _, a := range args {
		if strings.Contains(a, "delete") {
			t.Fatalf("%s must never receive a 'delete' argument, got %v", label, args)
		}
	}
}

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
	require.NoError(t, os.MkdirAll(cfg.SandboxDir, 0o755))
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))

	err := EnsureExisting("bubble-ensuretest-0000000000000000", cfg)
	require.NoError(t, err)
	require.Equal(t, 1, startCalls)
}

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
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(imageSourceHash(bubbleAgentDockerfile, cfg.ContainerdUser, extractBaseImageRef(bubbleAgentDockerfile))+"\n2026-01-01T00:00:00Z\n"), 0o644))
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))

	err := EnsureExisting(name, cfg)
	require.NoError(t, err)
}

func TestEnsureExisting_StaleMarkerDoesNotRebuild(t *testing.T) {
	restoreEnsureVars(t)

	name := "bubble-ensuretest-0000000000000000"
	runList = func(n string) ([]byte, error) { return []byte(`{"name":"x","status":"Running"}`), nil }
	runStart = func(n string, timeout string) ([]byte, error) {
		t.Fatal("runStart must never be called when state is already Running")
		return nil, nil
	}
	runShellExec = alwaysSucceedShell
	runCopy = func(src, dst string) ([]byte, error) {
		t.Fatal("EnsureExisting (export path) must never rebuild the image on a stale source-hash marker")
		return nil, nil
	}

	cfg := ensureTestConfig(t)
	require.NoError(t, os.MkdirAll(cfg.SandboxDir, 0o755))
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte("stale-mismatched-hash\n2026-01-01T00:00:00Z\n"), 0o644))
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))

	err := EnsureExisting(name, cfg)
	require.NoError(t, err)
}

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
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(imageSourceHash(bubbleAgentDockerfile, cfg.ContainerdUser, extractBaseImageRef(bubbleAgentDockerfile))+"\n2026-01-01T00:00:00Z\n"), 0o644))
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
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(imageSourceHash(bubbleAgentDockerfile, cfg.ContainerdUser, extractBaseImageRef(bubbleAgentDockerfile))+"\n2026-01-01T00:00:00Z\n"), 0o644))
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))

	err := EnsureExisting(name, cfg)
	require.NoError(t, err)
	require.Contains(t, script, `chown -R "1001:1001"`)
}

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
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(imageSourceHash(bubbleAgentDockerfile, cfg.ContainerdUser, extractBaseImageRef(bubbleAgentDockerfile))+"\n2026-01-01T00:00:00Z\n"), 0o644))

	err := EnsureExisting(name, cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "could not read cached sandbox user UID/GID")
}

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

func TestEnsure_ColdStartNoticeVisibleAtErrorLevel(t *testing.T) {
	restoreEnsureVars(t)

	runList = func(name string) ([]byte, error) { return nil, notFoundErr() }
	runCreate = func(name string, yamlDoc []byte) ([]byte, error) { return nil, nil }
	runStart = func(name string, timeout string) ([]byte, error) { return nil, nil }
	runShellExec = alwaysSucceedShell
	runCopy = alwaysSucceedCopy

	t.Setenv("BUBBLE_LOG_LEVEL", "error")
	logging.Init()
	t.Cleanup(func() { logging.Init() })

	cfg := ensureTestConfig(t)

	origStderr := os.Stderr
	r, w, err := os.Pipe()
	require.NoError(t, err)
	os.Stderr = w
	t.Cleanup(func() { os.Stderr = origStderr })

	ensureErr := Ensure("bubble-ensuretest-0000000000000000", cfg, testProjectDir)

	require.NoError(t, w.Close())
	os.Stderr = origStderr
	out, readErr := io.ReadAll(r)
	require.NoError(t, readErr)

	require.NoError(t, ensureErr)
	require.Contains(t, string(out), "bubble: creating and provisioning", "the cold-start notice must survive at BUBBLE_LOG_LEVEL=error because it bypasses slog")
}

func TestSetupLog_OpenPermsTruncate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sandbox")
	path := filepath.Join(dir, "setup.log")

	f, err := openTruncLog(path)
	require.NoError(t, err)
	_, err = f.Write([]byte("stale-content"))
	require.NoError(t, err)
	require.NoError(t, f.Close())

	di, err := os.Stat(dir)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), di.Mode().Perm())

	f2, err := openTruncLog(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = f2.Close() })

	fi, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), fi.Mode().Perm())

	content, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Empty(t, content, "O_TRUNC must wipe pre-existing content on each cold start")
}

func TestEnsure_ColdStartPartialLogOnFailure(t *testing.T) {
	restoreEnsureVars(t)

	runList = func(name string) ([]byte, error) { return nil, notFoundErr() }
	runCreate = func(name string, yamlDoc []byte) ([]byte, error) { return nil, nil }
	runStart = func(name, timeout string) ([]byte, error) {
		if setupSink != nil {
			_, _ = setupSink.Write([]byte("partial-provision-output"))
		}
		return nil, errors.New("start boom")
	}

	cfg := ensureTestConfig(t)
	err := Ensure("bubble-ensuretest-0000000000000000", cfg, testProjectDir)
	require.Error(t, err)

	content, readErr := os.ReadFile(cfg.SetupLogPath())
	require.NoError(t, readErr)
	require.Contains(t, string(content), "partial-provision-output", "partial transcript must survive on disk when provisioning fails")
}

func TestEnsure_StartFailureNamesSetupLogPath(t *testing.T) {
	restoreEnsureVars(t)

	runList = func(name string) ([]byte, error) { return nil, notFoundErr() }
	runCreate = func(name string, yamlDoc []byte) ([]byte, error) { return nil, nil }
	runStart = func(name, timeout string) ([]byte, error) { return nil, errors.New("start boom") }

	cfg := ensureTestConfig(t)
	err := Ensure("bubble-ensuretest-0000000000000000", cfg, testProjectDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), cfg.SetupLogPath())
}

func fakeExitError(code int) *exec.ExitError {
	cmd := exec.Command("sh", "-c", "exit "+strconv.Itoa(code))
	err := cmd.Run()
	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		panic("expected *exec.ExitError from a deliberately failing subprocess")
	}
	return exitErr
}
