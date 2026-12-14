package vm

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"bubble/internal/config"
	"bubble/internal/logging"
	"bubble/internal/preset"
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
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(markerHashFor(t, cfg)+"\n2026-01-01T00:00:00Z\n"), 0o644))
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
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(markerHashFor(t, cfg)+"\n2026-01-01T00:00:00Z\n"), 0o644))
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

func TestEnsure_NonexistentMountsNoWritableHostDirectory(t *testing.T) {
	restoreEnsureVars(t)

	var yamlDoc []byte
	runList = func(name string) ([]byte, error) { return nil, notFoundErr() }
	runCreate = func(name string, doc []byte) ([]byte, error) { yamlDoc = doc; return nil, nil }
	runStart = func(name string, timeout string) ([]byte, error) { return nil, nil }
	runShellExec = alwaysSucceedShell
	runCopy = alwaysSucceedCopy

	cfg := ensureTestConfig(t)
	require.NoError(t, Ensure("bubble-ensuretest-0000000000000000", cfg, testProjectDir))

	var limaCfg limaConfig
	require.NoError(t, yaml.Unmarshal(yamlDoc, &limaCfg))
	require.Equal(t, []limaMountEntry{{Location: testProjectDir, Writable: false}}, limaCfg.Mounts,
		"a per-project VM mounts exactly the project, read-only")
	for _, m := range limaCfg.Mounts {
		require.False(t, m.Writable, "a new VM must not mount any host directory writable: %s", m.Location)
		require.NotEqual(t, cfg.OutputDir(), m.Location, "the export output dir must not be mounted into the VM")
	}

	_, statErr := os.Stat(cfg.OutputDir())
	require.True(t, os.IsNotExist(statErr), "VM creation no longer needs the output dir; export creates it on demand")
}

func legacyMountListJSON(status, location string) []byte {
	return []byte(`{"name":"x","status":"` + status + `","config":{"mounts":[{"location":"/Users/someone/project","writable":false},{"location":"` + location + `","writable":true}]}}`)
}

func captureWarnings(t *testing.T) *bytes.Buffer {
	t.Helper()
	orig := warnSink
	t.Cleanup(func() { warnSink = orig })
	buf := &bytes.Buffer{}
	warnSink = buf
	return buf
}

func TestWarnLegacyOutputMount_PerProjectNamesTheRiskOfDestroy(t *testing.T) {
	restoreEnsureVars(t)
	warnings := captureWarnings(t)

	cfg := ensureTestConfig(t)
	runList = func(name string) ([]byte, error) { return legacyMountListJSON("Running", cfg.OutputDir()), nil }

	WarnLegacyOutputMount("bubble-ensuretest-0000000000000000", cfg)
	got := warnings.String()
	require.Contains(t, got, "still mounts "+cfg.OutputDir()+" writable")
	require.Contains(t, got, "deletes the sandbox workspace, the default patch file and the agent login", "the advice must not lead to losing the default patch")
	require.Contains(t, got, "bubble export -o <file>")
	require.Contains(t, got, "`bubble destroy`")
	require.NotContains(t, got, "--shared")
	require.Equal(t, 1, strings.Count(got, "\n"), "one line")
}

func TestWarnLegacyOutputMount_SharedNamesEveryProjectsWorkspace(t *testing.T) {
	restoreEnsureVars(t)
	warnings := captureWarnings(t)

	cfg := ensureTestConfig(t)
	outputRoot := filepath.Join(cfg.BaseDir, "output")
	runList = func(name string) ([]byte, error) { return legacyMountListJSON("Stopped", outputRoot+"/"), nil }

	WarnLegacyOutputMount(SharedVMName, cfg)
	got := warnings.String()
	require.Contains(t, got, "still mounts "+outputRoot+"/ writable", "a trailing slash in Lima's reported location must still match")
	require.Contains(t, got, "every project's sandbox workspace and agent login")
	require.Contains(t, got, "`bubble destroy --shared`")
	require.Contains(t, got, "`bubble shell --shared`")
}

func TestWarnLegacyOutputMount_IgnoresReadOnlyAndUnrelatedWritableMounts(t *testing.T) {
	restoreEnsureVars(t)
	warnings := captureWarnings(t)

	cfg := ensureTestConfig(t)
	runList = func(name string) ([]byte, error) {
		return []byte(`{"name":"x","status":"Running","config":{"mounts":[` +
			`{"location":"` + cfg.OutputDir() + `","writable":false},` +
			`{"location":"/Users/someone/scratch","writable":true}]}}`), nil
	}

	WarnLegacyOutputMount("bubble-ensuretest-0000000000000000", cfg)
	require.Empty(t, warnings.String(), "only a writable mount of bubble's own output dir is the legacy exposure")
}

func TestEnsure_NeverWarnsAboutLegacyMounts(t *testing.T) {
	restoreEnsureVars(t)
	warnings := captureWarnings(t)

	cfg := ensureTestConfig(t)
	listCalls := 0
	runList = func(name string) ([]byte, error) {
		listCalls++
		return legacyMountListJSON("Running", cfg.OutputDir()), nil
	}
	runShellExec = alwaysSucceedShell
	runCopy = alwaysSucceedCopy

	require.NoError(t, Ensure("bubble-ensuretest-0000000000000000", cfg, testProjectDir))
	require.NoError(t, EnsureExisting("bubble-ensuretest-0000000000000000", cfg))
	require.Empty(t, warnings.String(), "the warning belongs to the interactive shell only, not run/export/compose")
	require.Equal(t, 2, listCalls, "ensure paths must not make an extra limactl list call")
}

func TestWarnLegacyOutputMount_ListFailureIsSilent(t *testing.T) {
	restoreEnsureVars(t)
	warnings := captureWarnings(t)

	runList = func(name string) ([]byte, error) { return nil, errors.New("limactl unavailable") }
	WarnLegacyOutputMount("bubble-ensuretest-0000000000000000", ensureTestConfig(t))
	require.Empty(t, warnings.String(), "a best-effort check must never block or print on failure")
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
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(markerHashFor(t, cfg)+"\n2026-01-01T00:00:00Z\n"), 0o644))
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
	claude, err := preset.LoadBuiltin("claude-code")
	require.NoError(t, err)
	cfg.Presets = []preset.Preset{claude}

	require.NoError(t, os.MkdirAll(cfg.SandboxDir, 0o755))
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(markerHashFor(t, cfg)+"\n2026-01-01T00:00:00Z\n"), 0o644))
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))

	require.NoError(t, EnsureExisting(name, cfg))

	var script string
	for _, call := range calls {
		if len(call) >= 4 && call[0] == "sudo" && call[1] == "sh" && call[2] == "-c" {
			script = call[3]
			break
		}
	}
	require.NotEmpty(t, script, "expected a \"sudo\", \"sh\", \"-c\"-shaped runShellExec call for ensureCredentialPaths, got calls %v", calls)
	require.Contains(t, script, "/home/"+cfg.ContainerdUser+"/.claude",
		"and it must actually provision the selection's credential paths")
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
	cfg.Presets = []preset.Preset{credentialTestPreset()}
	require.NoError(t, os.MkdirAll(cfg.SandboxDir, 0o755))
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(markerHashFor(t, cfg)+"\n2026-01-01T00:00:00Z\n"), 0o644))
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))

	err := EnsureExisting(name, cfg)
	require.NoError(t, err)
	require.Contains(t, script, "chown -R '1001:1001'")
	require.Contains(t, script, "chown -h '1001:1001'")
}

func credentialTestPreset() preset.Preset {
	return preset.New("creds", []preset.Mount{
		{Path: ".creds", Kind: "dir", Mode: "0700"},
		{Path: ".creds.json", Kind: "file", Mode: "0600", Init: "{}"},
	}, nil, "echo creds", "", "creds", []byte("name: creds\n"))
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
	cfg.Presets = []preset.Preset{credentialTestPreset()}
	require.NoError(t, os.MkdirAll(cfg.SandboxDir, 0o755))
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(markerHashFor(t, cfg)+"\n2026-01-01T00:00:00Z\n"), 0o644))

	err := EnsureExisting(name, cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "could not read cached sandbox user UID/GID")
}

func TestEnsureCredentialPaths_BareDefaultNeedsNoUIDCache(t *testing.T) {
	restoreEnsureVars(t)

	name := "bubble-ensuretest-0000000000000000"
	var provisionCalls int
	runList = func(n string) ([]byte, error) { return []byte(`{"name":"x","status":"Running"}`), nil }
	runShellExec = func(n string, args ...string) ([]byte, error) {
		if len(args) >= 4 && args[0] == "sudo" && args[1] == "sh" && args[2] == "-c" {
			provisionCalls++
		}
		return []byte("present\n"), nil
	}
	runCopy = func(src, dst string) ([]byte, error) {
		t.Fatal("runCopy (part of buildImage) must never be called when the image-built marker is present")
		return nil, nil
	}

	cfg := ensureTestConfig(t)
	require.NoError(t, os.MkdirAll(cfg.SandboxDir, 0o755))
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(markerHashFor(t, cfg)+"\n2026-01-01T00:00:00Z\n"), 0o644))

	require.NoError(t, EnsureExisting(name, cfg))
	require.Zero(t, provisionCalls,
		"a bare sandbox has no credential paths, so it must not pay a VM round trip to run a no-op script")
}

func captureCredentialPaths(t *testing.T, vmName string, cfg config.Config) (string, string) {
	t.Helper()
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })

	var script string
	runShellExec = func(n string, args ...string) ([]byte, error) {
		if len(args) >= 4 && args[0] == "sudo" && args[1] == "sh" && args[2] == "-c" {
			script = args[3]
		}
		return []byte("present\n"), nil
	}

	origStderr := os.Stderr
	r, w, err := os.Pipe()
	require.NoError(t, err)
	os.Stderr = w
	defer func() { os.Stderr = origStderr }()

	credErr := ensureCredentialPaths(vmName, cfg)

	require.NoError(t, w.Close())
	os.Stderr = origStderr
	out, readErr := io.ReadAll(r)
	require.NoError(t, readErr)
	require.NoError(t, credErr)

	return string(out), script
}

func sharedCredentialTestConfig(t *testing.T) config.Config {
	t.Helper()
	cfg := ensureTestConfig(t)
	cfg.Presets = []preset.Preset{credentialTestPreset()}
	require.NoError(t, os.MkdirAll(cfg.SandboxDir, 0o755))
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))
	return cfg
}

func TestEnsureCredentialPaths_SharedWarnsOnce(t *testing.T) {
	t.Run("shared mode warns on the first launch and never again", func(t *testing.T) {
		cfg := sharedCredentialTestConfig(t)

		first, _ := captureCredentialPaths(t, SharedVMName, cfg)
		require.Contains(t, first, "bubble: warning:")
		require.Contains(t, first, "one-time setup step, not a login failure")
		require.FileExists(t, cfg.SharedCredentialsMarkerPath(),
			"the sentinel must be written after the credential script succeeds")

		second, _ := captureCredentialPaths(t, SharedVMName, cfg)
		require.Empty(t, second, "the notice must not reappear on a later launch")
	})

	t.Run("per-project mode never warns", func(t *testing.T) {
		cfg := sharedCredentialTestConfig(t)

		out, _ := captureCredentialPaths(t, cfg.Name, cfg)
		require.Empty(t, out)
		require.NoFileExists(t, cfg.SharedCredentialsMarkerPath())
	})

	t.Run("a bare shared sandbox never warns", func(t *testing.T) {
		cfg := sharedCredentialTestConfig(t)
		cfg.Presets = nil

		out, _ := captureCredentialPaths(t, SharedVMName, cfg)
		require.Empty(t, out, "with no preset there are no credential paths to move")
		require.NoFileExists(t, cfg.SharedCredentialsMarkerPath())
	})
}

func TestEnsureCredentialPaths_NoLegacyMigration(t *testing.T) {
	cfg := sharedCredentialTestConfig(t)

	_, script := captureCredentialPaths(t, SharedVMName, cfg)

	legacy := "/home/" + cfg.ContainerdUser + "/.creds"
	require.NotContains(t, script, "'"+legacy+"'",
		"the legacy pooled path must never appear in the provisioning script")
	require.Contains(t, script, "/home/"+cfg.ContainerdUser+"/credentials/"+cfg.Name+"/.creds")
	for _, verb := range []string{"cp ", "mv ", "rsync", "stat "} {
		require.NotContains(t, script, verb, "no migration machinery may exist")
	}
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

func TestEnsureForObserver_ComposeShapedCfgDoesNotRebuildAPresetImage(t *testing.T) {
	restoreEnsureVars(t)

	const name = "bubble-ensuretest-0000000000000000"
	cfg := ensureTestConfig(t)

	claude, err := preset.LoadBuiltin("claude-code")
	require.NoError(t, err)
	withPreset := cfg
	withPreset.Presets = []preset.Preset{claude}

	presetSrc, err := imageSourceFor(name, withPreset)
	require.NoError(t, err)

	writePresetMarker := func() {
		require.NoError(t, os.MkdirAll(filepath.Dir(cfg.ImageBuiltMarkerPath()), 0o755))
		require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(),
			[]byte(renderMarker(presetSrc, withPreset)), 0o644))
	}
	selectionLine := func() string {
		data, readErr := os.ReadFile(cfg.ImageBuiltMarkerPath())
		require.NoError(t, readErr)
		return markerLine(data, markerLineSelection)
	}

	require.NoError(t, os.MkdirAll(filepath.Dir(cfg.RunUserIDsCachePath()), 0o755))
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))

	var sawBuild bool
	runList = func(string) ([]byte, error) { return []byte(`{"name":"x","status":"Running"}`), nil }
	runCopy = alwaysSucceedCopy
	runShellExec = func(vmName string, args ...string) ([]byte, error) {
		for _, a := range args {
			if a == "build" {
				sawBuild = true
			}
		}
		return alwaysSucceedShell(vmName, args...)
	}

	writePresetMarker()
	require.Equal(t, "claude-code", selectionLine())
	require.NoError(t, Ensure(name, cfg, testProjectDir))
	require.True(t, sawBuild, "a preset-less cfg on the launch path must rebuild")
	require.Equal(t, "", selectionLine(), "...and that rebuild is to a bare image")

	sawBuild = false
	writePresetMarker()
	require.NoError(t, EnsureForObserver(name, cfg, testProjectDir))
	require.False(t, sawBuild,
		"a compose-shaped cfg must not rebuild a preset image it was never able to ask for")
	require.Equal(t, "claude-code", selectionLine(),
		"the marker's selection must survive a compose command")
}
