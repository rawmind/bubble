package vm

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"bubble/internal/config"
	"bubble/internal/subprocess"
)

func fakeSignalError(t *testing.T, sig syscall.Signal) *exec.ExitError {
	t.Helper()
	cmd := exec.Command("sh", "-c", "kill -"+strconv.Itoa(int(sig))+" $$")
	err := cmd.Run()
	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("expected *exec.ExitError from a signal-killed subprocess, got %T", err)
	}
	return exitErr
}

func composeFakeExec(t *testing.T, order *[]string, capturedComposeArgs *[]string, upOut []byte, upErr error) func(string, ...string) ([]byte, error) {
	t.Helper()
	return func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "image inspect"):
			*order = append(*order, "image")
			return []byte("[{}]"), nil
		case strings.Contains(joined, "network inspect"):
			*order = append(*order, "net")
			return []byte("[{}]"), nil
		case strings.Contains(joined, "sudo cat"):
			return []byte(patchedConflist), nil
		case len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME":
			return []byte("/home/testuser\n"), nil
		case len(args) >= 2 && args[0] == "mkdir" && args[1] == "-p":
			return []byte(""), nil
		case len(args) >= 2 && args[0] == "sudo" && args[1] == "rsync":
			*order = append(*order, "sync")
			return []byte(""), nil
		case len(args) >= 2 && args[0] == "sudo" && args[1] == "chown":
			return []byte(""), nil
		case strings.Contains(joined, "compose") && strings.Contains(joined, "up"):
			*order = append(*order, "compose")
			*capturedComposeArgs = args
			return upOut, upErr
		default:
			t.Fatalf("unexpected runShellExec args: %v", args)
			return nil, nil
		}
	}
}

func stubComposeRsyncPush(t *testing.T, vmName string, order *[]string) {
	t.Helper()
	stageFakeLimaSSHConfig(t, vmName)
	orig := runRsyncPush
	origDrift := checkComposeDrift
	t.Cleanup(func() {
		runRsyncPush = orig
		checkComposeDrift = origDrift
	})
	runRsyncPush = func(args ...string) ([]byte, error) {
		if order != nil {
			*order = append(*order, "sync")
		}
		return []byte(""), nil
	}
	checkComposeDrift = func(string, config.Config, string, string) error { return nil }
	stubComposeWorkspaceState(t, workspaceAbsent, false)
}

func stubComposeWorkspaceState(t *testing.T, state workspaceState, marked bool) *int {
	t.Helper()
	origProbe, origRead, origWrite, origClear := probeWorkspaceState, workspaceSyncSentinelPresent, writeWorkspaceSyncSentinel, clearWorkspaceSyncSentinel
	t.Cleanup(func() {
		probeWorkspaceState, workspaceSyncSentinelPresent, writeWorkspaceSyncSentinel, clearWorkspaceSyncSentinel = origProbe, origRead, origWrite, origClear
	})
	marks := 0
	probeWorkspaceState = func(string, config.Config, string) (workspaceState, error) { return state, nil }
	workspaceSyncSentinelPresent = func(string, config.Config) (bool, error) { return marked, nil }
	clearWorkspaceSyncSentinel = func(string, config.Config) error { return nil }
	writeWorkspaceSyncSentinel = func(string, config.Config) error { marks++; return nil }
	return &marks
}

func TestComposeUp_PopulatedWorkspaceIsNotRecopied(t *testing.T) {
	routeShellOutputToShellExec(t)
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })
	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
	var order, composeArgs []string
	runShellExec = composeFakeExec(t, &order, &composeArgs, []byte("Creating container foo\n"), nil)
	runCopy = func(src, dst string) ([]byte, error) { return nil, nil }
	stubComposeRsyncPush(t, cfg.Name, &order)
	marks := stubComposeWorkspaceState(t, workspacePopulated, true)

	require.NoError(t, ComposeUp(cfg.Name, cfg, t.TempDir(), "compose.yaml", false, nil))
	require.Equal(t, []string{"image", "net", "compose"}, order)
	require.Zero(t, *marks)
}

func TestComposeUp_DriftStopsBeforeTheStackStarts(t *testing.T) {
	routeShellOutputToShellExec(t)
	origShell := runShellExec
	t.Cleanup(func() { runShellExec = origShell })
	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
	var order, composeArgs []string
	runShellExec = composeFakeExec(t, &order, &composeArgs, nil, nil)
	stubComposeRsyncPush(t, cfg.Name, &order)
	stubComposeWorkspaceState(t, workspacePopulated, true)
	checkComposeDrift = func(string, config.Config, string, string) error { return errors.New("drift") }

	require.EqualError(t, ComposeUp(cfg.Name, cfg, t.TempDir(), "compose.yaml", false, nil), "drift")
	require.Equal(t, []string{"image"}, order)
}

func TestGuardAgainstComposeDrift(t *testing.T) {
	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
	projectDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(projectDir, "compose.yaml"), []byte("services: {}\n"), 0o644))
	origOutput, origRead := runShellOutput, readWorkspaceFile
	t.Cleanup(func() { runShellOutput, readWorkspaceFile = origOutput, origRead })
	runShellOutput = func(string, ...string) ([]byte, []byte, error) { return []byte("/home/testuser\n"), nil, nil }

	for name, tc := range map[string]struct {
		body string
		err  error
		want string
	}{
		"identical":  {body: "services: {}\n"},
		"different":  {body: "services: {evil: {privileged: true}}\n", want: "bubble run --sync"},
		"unreadable": {err: errors.New("no such file"), want: "no such file"},
	} {
		t.Run(name, func(t *testing.T) {
			readWorkspaceFile = func(_, vmFile string, limit int) ([]byte, error) {
				require.Equal(t, len("services: {}\n")+1, limit)
				require.Equal(t, "/home/testuser/workspace/compose.yaml", vmFile)
				return []byte(tc.body), tc.err
			}
			err := guardAgainstComposeDrift(cfg.Name, cfg, projectDir, "compose.yaml")
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestComposeUp_CallOrderImageSyncNetworkCompose(t *testing.T) {
	routeShellOutputToShellExec(t)
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
	projectDir := t.TempDir()

	var order []string
	var composeArgs []string
	runShellExec = composeFakeExec(t, &order, &composeArgs, []byte("Creating container foo\n"), nil)
	runCopy = func(src, dst string) ([]byte, error) { return nil, nil }

	stubComposeRsyncPush(t, cfg.Name, &order)

	err := ComposeUp(cfg.Name, cfg, projectDir, "compose.yaml", false, nil)
	require.NoError(t, err)

	require.Equal(t, []string{"image", "sync", "net", "compose"}, order,
		"ensureShellImage must precede the workspace copy must precede EnsureNetwork must precede compose up")
}

func TestComposeUp_ComposeArgvPinsProjectAndFile(t *testing.T) {
	routeShellOutputToShellExec(t)
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
	projectDir := t.TempDir()

	var order []string
	var composeArgs []string
	runShellExec = composeFakeExec(t, &order, &composeArgs, []byte(""), nil)
	runCopy = func(src, dst string) ([]byte, error) { return nil, nil }

	stubComposeRsyncPush(t, cfg.Name, &order)

	require.NoError(t, ComposeUp(cfg.Name, cfg, projectDir, "compose.yaml", false, nil))

	expected := []string{
		"sudo", "nerdctl", "compose",
		"-p", composeProjectNameFor(cfg.Name),
		"-f", "/home/testuser/workspace/compose.yaml",
		"--project-directory", "/home/testuser/workspace",
		"up", "-d",
	}
	require.Equal(t, expected, composeArgs,
		"-p must be composeProjectNameFor(cfg.Name), never a bare directory basename")
}

func TestComposeUp_NamedServicesAppendedAfterUpD(t *testing.T) {
	routeShellOutputToShellExec(t)
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
	projectDir := t.TempDir()

	var order []string
	var composeArgs []string
	runShellExec = composeFakeExec(t, &order, &composeArgs, []byte(""), nil)
	runCopy = func(src, dst string) ([]byte, error) { return nil, nil }

	stubComposeRsyncPush(t, cfg.Name, &order)

	require.NoError(t, ComposeUp(cfg.Name, cfg, projectDir, "compose.yaml", false, []string{"web", "api"}))

	expected := []string{
		"sudo", "nerdctl", "compose",
		"-p", composeProjectNameFor(cfg.Name),
		"-f", "/home/testuser/workspace/compose.yaml",
		"--project-directory", "/home/testuser/workspace",
		"up", "-d", "web", "api",
	}
	require.Equal(t, expected, composeArgs,
		"named services must be appended as trailing operands after `up -d`, in the given order")
}

func TestComposeUp_NoSyncSkipsWorkspaceRsync(t *testing.T) {
	stubUnfinishedCopy(t, false)
	routeShellOutputToShellExec(t)
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
	projectDir := t.TempDir()

	var order []string
	var composeArgs []string
	runShellExec = composeFakeExec(t, &order, &composeArgs, []byte(""), nil)
	runCopy = func(src, dst string) ([]byte, error) { return nil, nil }

	require.NoError(t, ComposeUp(cfg.Name, cfg, projectDir, "compose.yaml", true, nil))
	require.NotContains(t, order, "sync", "--no-sync must skip the workspace rsync")
}

func TestComposeUp_WritesComposeLogOnSuccess(t *testing.T) {
	routeShellOutputToShellExec(t)
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
	projectDir := t.TempDir()

	transcript := []byte("Creating container foo\nStarted foo\n")
	var order []string
	var composeArgs []string
	runShellExec = composeFakeExec(t, &order, &composeArgs, transcript, nil)
	runCopy = func(src, dst string) ([]byte, error) { return nil, nil }

	stubComposeRsyncPush(t, cfg.Name, &order)

	require.NoError(t, ComposeUp(cfg.Name, cfg, projectDir, "compose.yaml", false, nil))

	logged, err := os.ReadFile(cfg.ComposeLogPath())
	require.NoError(t, err)
	require.Equal(t, transcript, logged, "the up transcript must be truncate-written to compose.log verbatim")
}

func TestComposeUp_FailureNamesComposeLogPath(t *testing.T) {
	routeShellOutputToShellExec(t)
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
	projectDir := t.TempDir()

	var order []string
	var composeArgs []string
	runShellExec = composeFakeExec(t, &order, &composeArgs, []byte("boom"), fakeExitError(1))
	runCopy = func(src, dst string) ([]byte, error) { return nil, nil }

	stubComposeRsyncPush(t, cfg.Name, &order)

	err := ComposeUp(cfg.Name, cfg, projectDir, "compose.yaml", false, nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), cfg.ComposeLogPath(), "an up failure must name the compose.log path")
}

func TestComposeUp_StaleBridgeDiagnosticNamesDestroy(t *testing.T) {
	stubUnfinishedCopy(t, false)
	routeShellOutputToShellExec(t)
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
	projectDir := t.TempDir()

	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "image inspect"):
			return []byte("[{}]"), nil
		case len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME":
			return []byte("/home/testuser\n"), nil
		case len(args) >= 2 && args[0] == "mkdir" && args[1] == "-p":
			return []byte(""), nil
		case len(args) >= 2 && args[0] == "sudo" && args[1] == "rsync":
			return []byte(""), nil
		case len(args) >= 2 && args[0] == "sudo" && args[1] == "chown":
			return []byte(""), nil
		case strings.Contains(joined, "network inspect"):
			return []byte("no such object"), fakeExitError(1)
		case strings.Contains(joined, "ip link delete"):
			return []byte(`Cannot find device "br-bb4e376249b6"`), fakeExitError(1)
		case strings.Contains(joined, "network create"):
			return []byte("Error: network bubblecompose0000000000000000_default already has an IP address different from br-abc123def"), fakeExitError(1)
		default:
			t.Fatalf("unexpected runShellExec args: %v", args)
			return nil, nil
		}
	}
	runCopy = func(src, dst string) ([]byte, error) { return nil, nil }

	stubComposeRsyncPush(t, cfg.Name, nil)

	err := ComposeUp(cfg.Name, cfg, projectDir, "compose.yaml", false, nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "bubble destroy",
		"a stale-bridge re-up must point the user at bubble destroy (Pitfall 3), never an opaque nerdctl error")
}

func staleBridgeFakeExec(t *testing.T) func(string, ...string) ([]byte, error) {
	t.Helper()
	return func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "image inspect"):
			return []byte("[{}]"), nil
		case len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME":
			return []byte("/home/testuser\n"), nil
		case len(args) >= 2 && args[0] == "mkdir" && args[1] == "-p":
			return []byte(""), nil
		case len(args) >= 2 && args[0] == "sudo" && args[1] == "rsync":
			return []byte(""), nil
		case len(args) >= 2 && args[0] == "sudo" && args[1] == "chown":
			return []byte(""), nil
		case strings.Contains(joined, "network inspect"):
			return []byte("no such object"), fakeExitError(1)
		case strings.Contains(joined, "ip link delete"):
			return []byte(`Cannot find device "br-abc123def456"`), fakeExitError(1)
		case strings.Contains(joined, "network create"):
			return []byte("Error: network foo_default already has an IP address different from br-abc123def"), fakeExitError(1)
		default:
			t.Fatalf("unexpected runShellExec args: %v", args)
			return nil, nil
		}
	}
}

func TestComposeUp_StaleBridgeMessage(t *testing.T) {
	stubUnfinishedCopy(t, false)
	routeShellOutputToShellExec(t)
	t.Run("shared mode names the exact bridge link, never the whole-VM teardown", func(t *testing.T) {
		origShell, origCopy := runShellExec, runCopy
		t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

		cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
		runShellExec = staleBridgeFakeExec(t)
		runCopy = func(src, dst string) ([]byte, error) { return nil, nil }

		err := ComposeUp(SharedVMName, cfg, t.TempDir(), "compose.yaml", true, nil)
		require.Error(t, err)
		msg := err.Error()
		require.Contains(t, msg, "ip link delete "+bridgeInterfaceFor(networkNameFor(cfg.Name)),
			"the remediation must name the actual leaked bridge link — `nerdctl network rm` cannot clear it "+
				"(after down the conflist is already gone, and nerdctl skips bridge teardown anyway)")
		require.NotContains(t, msg, "network rm",
			"advising nerdctl network rm is a no-op for a stale bridge and must not be suggested")
		require.Contains(t, msg, SharedVMName,
			"a shared-bound stale bridge must reference the shared VM by name")
		require.NotContains(t, msg, "destroy",
			"a shared-bound stale bridge must never steer the user at the whole-VM destroy command")
	})

	t.Run("per-project mode keeps the bubble destroy escape hatch", func(t *testing.T) {
		origShell, origCopy := runShellExec, runCopy
		t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

		cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
		runShellExec = staleBridgeFakeExec(t)
		runCopy = func(src, dst string) ([]byte, error) { return nil, nil }

		err := ComposeUp(cfg.Name, cfg, t.TempDir(), "compose.yaml", true, nil)
		require.Error(t, err)
		require.Contains(t, err.Error(), "bubble destroy",
			"the per-project stale-bridge remediation must keep naming bubble destroy")
		require.Contains(t, err.Error(), "ip link delete "+bridgeInterfaceFor(networkNameFor(cfg.Name)),
			"per-project users must also get the targeted, non-destructive command")
	})
}

func TestComposeUp_StaleBridgeInComposeOutputIsClassified(t *testing.T) {
	stubUnfinishedCopy(t, false)
	routeShellOutputToShellExec(t)
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
	projectDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(projectDir, "compose.yaml"),
		[]byte("services:\n  mongodb:\n    image: mongo:7.0\n"), 0o644))

	cniFatal := []byte(`time="2026-08-03T20:03:37+02:00" level=fatal msg="failed to create shim task: ` +
		`failed to call cni.Setup: plugin type=\"bridge\" failed (add): failed to set bridge addr: ` +
		`\"br-dc2028d39c31\" already has an IP address different from 10.4.2.1/24"`)

	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "image inspect"):
			return []byte("[{}]"), nil
		case len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME":
			return []byte("/home/testuser\n"), nil
		case strings.Contains(joined, "network inspect"):
			return []byte("[{}]"), nil
		case strings.Contains(joined, "sudo cat"):
			return []byte(patchedConflist), nil
		case strings.Contains(joined, "compose"):
			return cniFatal, fakeExitError(1)
		default:
			return nil, nil
		}
	}
	runCopy = func(src, dst string) ([]byte, error) { return nil, nil }

	err := ComposeUp(SharedVMName, cfg, projectDir, "compose.yaml", true, nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "ip link delete",
		"the CNI bridge-address failure surfaces from `nerdctl compose up` (container start), NOT from "+
			"network create — classifying only EnsureNetwork's error left users with a raw nerdctl fatal")
	require.NotContains(t, err.Error(), "Failed to bring compose stack up",
		"a recognised stale-bridge failure must not fall through to the generic compose-up wrapper")
}

func TestComposeUp_CleanNetworkEmitsNoStaleBridgeDiagnostic(t *testing.T) {
	stubUnfinishedCopy(t, false)
	routeShellOutputToShellExec(t)
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
	projectDir := t.TempDir()

	var order []string
	var composeArgs []string
	runShellExec = composeFakeExec(t, &order, &composeArgs, []byte("Creating container foo\n"), nil)
	runCopy = func(src, dst string) ([]byte, error) { return nil, nil }

	stubComposeRsyncPush(t, cfg.Name, &order)

	err := ComposeUp(cfg.Name, cfg, projectDir, "compose.yaml", false, nil)
	require.NoError(t, err, "a clean EnsureNetwork success must not surface the stale-bridge diagnostic (no false positive)")
}

func TestCountStarted_DistinctServicesExcludingNetwork(t *testing.T) {
	t.Run("multi-line create+start transcript counts distinct containers once", func(t *testing.T) {
		out := []byte(strings.Join([]string{
			"Creating network foo_default",
			"Creating container foo-api-1",
			"Creating container foo-db-1",
			"Starting container foo-api-1",
			"Starting container foo-db-1",
			"",
		}, "\n"))
		require.Equal(t, 2, countStarted(out),
			"two services each on a Creating and a Starting line must count as 2, and the Creating network line must not inflate it (WR-04)")
	})

	t.Run("columnar Container NAME Started form counts once per service", func(t *testing.T) {
		out := []byte(strings.Join([]string{
			"Container foo-api-1  Creating",
			"Container foo-api-1  Created",
			"Container foo-api-1  Starting",
			"Container foo-api-1  Started",
			"",
		}, "\n"))
		require.Equal(t, 1, countStarted(out),
			"a single service emitting four lifecycle lines must count as exactly 1 (WR-04)")
	})

	t.Run("network and volume only transcript counts zero", func(t *testing.T) {
		out := []byte("Creating network foo_default\nCreating volume foo_data\n")
		require.Equal(t, 0, countStarted(out),
			"network and volume lines are not services and must never be counted (WR-04)")
	})
}

func TestIsStaleBridgeError_Classifier(t *testing.T) {
	require.True(t, isStaleBridgeError("network foo already has an ip address different from br-123"))
	require.True(t, isStaleBridgeError(strings.ToLower("Already Has An IP Address Different From br-123")))
	require.False(t, isStaleBridgeError("no such network"))
	require.False(t, isStaleBridgeError(""))
}

func TestDeclaredNetworkKeys_ParsesTopLevelNetworksSorted(t *testing.T) {
	t.Run("declared networks return sorted keys", func(t *testing.T) {
		keys, err := declaredNetworkKeys([]byte("services:\n  a: {image: x}\nnetworks:\n  app:\n  data:\n"))
		require.NoError(t, err)
		require.Equal(t, []string{"app", "data"}, keys)
	})
	t.Run("no networks section returns empty", func(t *testing.T) {
		keys, err := declaredNetworkKeys([]byte("services:\n  a: {image: x}\n"))
		require.NoError(t, err)
		require.Empty(t, keys, "a compose file without a top-level networks: must yield no override keys")
	})
}

func TestComposeNetworkOverrideYAML_MapsEachKeyToExternalBubbleNet(t *testing.T) {
	out, err := composeNetworkOverrideYAML([]string{"app"}, "bubble-proj_default")
	require.NoError(t, err)

	var doc struct {
		Networks map[string]struct {
			Name     string `yaml:"name"`
			External bool   `yaml:"external"`
		} `yaml:"networks"`
	}
	require.NoError(t, yaml.Unmarshal(out, &doc))

	app, ok := doc.Networks["app"]
	require.True(t, ok, "the declared network key must be present in the override")
	require.Equal(t, "bubble-proj_default", app.Name,
		"each declared network must be remapped to bubble's managed <project>_default network name")
	require.True(t, app.External,
		"the remapped network must be external so compose adopts bubble's pre-created, loopback-patched network instead of creating its own unpatched bridge")
}

func TestComposeUp_DeclaredNetworkInjectsExternalOverride(t *testing.T) {
	routeShellOutputToShellExec(t)
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
	projectDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(projectDir, "compose.yaml"),
		[]byte("services:\n  api:\n    image: alpine\n    networks: [app]\nnetworks:\n  app:\n"), 0o644))

	var order []string
	var composeArgs []string
	runShellExec = composeFakeExec(t, &order, &composeArgs, []byte("Creating container api\n"), nil)

	var copiedOverride []byte
	runCopy = func(src, dst string) ([]byte, error) {
		data, err := os.ReadFile(src)
		require.NoError(t, err)
		copiedOverride = data
		return nil, nil
	}

	stubComposeRsyncPush(t, cfg.Name, &order)

	require.NoError(t, ComposeUp(cfg.Name, cfg, projectDir, "compose.yaml", false, nil))

	proj := composeProjectNameFor(cfg.Name)
	overridePath := "/tmp/bubble-compose-override-" + proj + ".yaml"
	expected := []string{
		"sudo", "nerdctl", "compose",
		"-p", proj,
		"-f", "/home/testuser/workspace/compose.yaml",
		"-f", overridePath,
		"--project-directory", "/home/testuser/workspace",
		"up", "-d",
	}
	require.Equal(t, expected, composeArgs,
		"a compose file declaring a top-level network must add a second -f override (after the base file) that pins services to bubble's <project>_default network")

	var doc struct {
		Networks map[string]struct {
			Name     string `yaml:"name"`
			External bool   `yaml:"external"`
		} `yaml:"networks"`
	}
	require.NoError(t, yaml.Unmarshal(copiedOverride, &doc))
	require.Equal(t, networkNameFor(cfg.Name), doc.Networks["app"].Name)
	require.True(t, doc.Networks["app"].External)
}

func TestComposeUp_NoDeclaredNetworkOmitsOverride(t *testing.T) {
	routeShellOutputToShellExec(t)
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
	projectDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(projectDir, "compose.yaml"),
		[]byte("services:\n  api:\n    image: alpine\n"), 0o644))

	var order []string
	var composeArgs []string
	runShellExec = composeFakeExec(t, &order, &composeArgs, []byte("Creating container api\n"), nil)
	copyCalled := false
	runCopy = func(src, dst string) ([]byte, error) { copyCalled = true; return nil, nil }

	stubComposeRsyncPush(t, cfg.Name, &order)

	require.NoError(t, ComposeUp(cfg.Name, cfg, projectDir, "compose.yaml", false, nil))

	expected := []string{
		"sudo", "nerdctl", "compose",
		"-p", composeProjectNameFor(cfg.Name),
		"-f", "/home/testuser/workspace/compose.yaml",
		"--project-directory", "/home/testuser/workspace",
		"up", "-d",
	}
	require.Equal(t, expected, composeArgs,
		"a compose file with no declared networks must not inject an override -f (the implicit <project>_default already co-locates the session)")
	require.False(t, copyCalled, "no override file should be staged when the compose file declares no networks")
}

func composeDownFakeExec(t *testing.T, captured *[]string, out []byte, cerr error) func(string, ...string) ([]byte, error) {
	t.Helper()
	return func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME":
			return []byte("/home/testuser\n"), nil
		case strings.Contains(joined, "compose") && strings.Contains(joined, "down"):
			*captured = args
			return out, cerr
		default:
			t.Fatalf("unexpected runShellExec args: %v", args)
			return nil, nil
		}
	}
}

func TestComposeDown_DefaultArgvOmitsVolumes(t *testing.T) {
	routeShellOutputToShellExec(t)
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")

	var captured []string
	runShellExec = composeDownFakeExec(t, &captured, []byte(""), nil)

	require.NoError(t, ComposeDown(cfg.Name, cfg, t.TempDir(), "compose.yaml", false))

	expected := []string{
		"sudo", "nerdctl", "compose",
		"-p", composeProjectNameFor(cfg.Name),
		"-f", "/home/testuser/workspace/compose.yaml",
		"--project-directory", "/home/testuser/workspace",
		"down",
	}
	require.Equal(t, expected, captured,
		"default down must pin -p/-f like up and end with a bare `down`")
	require.NotContains(t, captured, "-v", "default down must preserve named volumes")
}

func TestComposeDown_VolumesFlagAppendsV(t *testing.T) {
	routeShellOutputToShellExec(t)
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")

	var captured []string
	runShellExec = composeDownFakeExec(t, &captured, []byte(""), nil)

	require.NoError(t, ComposeDown(cfg.Name, cfg, t.TempDir(), "compose.yaml", true))

	require.Equal(t, "-v", captured[len(captured)-1], "--volumes must append -v as the final argv element")
	require.Equal(t, "down", captured[len(captured)-2], "-v must immediately follow down")
}

func TestComposeDown_WritesComposeLogOnSuccess(t *testing.T) {
	routeShellOutputToShellExec(t)
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")

	transcript := []byte("Removing container foo\nRemoving network bubblecompose0000000000000000_default\n")
	var captured []string
	runShellExec = composeDownFakeExec(t, &captured, transcript, nil)

	require.NoError(t, ComposeDown(cfg.Name, cfg, t.TempDir(), "compose.yaml", false))

	logged, err := os.ReadFile(cfg.ComposeLogPath())
	require.NoError(t, err)
	require.Equal(t, transcript, logged, "the down transcript must be truncate-written to compose.log verbatim")
}

func TestComposeDown_FailureNamesComposeLogPath(t *testing.T) {
	routeShellOutputToShellExec(t)
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")

	var captured []string
	runShellExec = composeDownFakeExec(t, &captured, []byte("boom"), fakeExitError(1))

	err := ComposeDown(cfg.Name, cfg, t.TempDir(), "compose.yaml", false)
	require.Error(t, err)
	require.Contains(t, err.Error(), cfg.ComposeLogPath(), "a down failure must name the compose.log path")
}

func composeGuestHomeExec(t *testing.T) func(string, ...string) ([]byte, error) {
	t.Helper()
	return func(name string, args ...string) ([]byte, error) {
		if len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME" {
			return []byte("/home/testuser\n"), nil
		}
		t.Fatalf("unexpected runShellExec args: %v", args)
		return nil, nil
	}
}

func TestComposeLogs_FollowRoutesThroughStreamSeam(t *testing.T) {
	routeShellOutputToShellExec(t)
	origExec, origStream := runShellExec, runShellStream
	t.Cleanup(func() { runShellExec, runShellStream = origExec, origStream })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")

	runShellExec = composeGuestHomeExec(t)
	var streamArgs []string
	runShellStream = func(name string, args ...string) error {
		streamArgs = args
		return nil
	}

	require.NoError(t, ComposeLogs(cfg.Name, cfg, "compose.yaml", "api", true, 0))

	expected := []string{
		"sudo", "nerdctl", "compose",
		"-p", composeProjectNameFor(cfg.Name),
		"-f", "/home/testuser/workspace/compose.yaml",
		"--project-directory", "/home/testuser/workspace",
		"logs", "-f", "api",
	}
	require.Equal(t, expected, streamArgs,
		"follow logs must route through the timeout-free runShellStream seam with -f and the service positional (Pitfall 1)")
}

func TestComposeLogs_TailRoutesThroughBufferedExec(t *testing.T) {
	routeShellOutputToShellExec(t)
	origExec, origStream := runShellExec, runShellStream
	t.Cleanup(func() { runShellExec, runShellStream = origExec, origStream })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")

	var captured []string
	runShellExec = func(name string, args ...string) ([]byte, error) {
		if len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME" {
			return []byte("/home/testuser\n"), nil
		}
		captured = args
		return []byte(""), nil
	}
	runShellStream = func(name string, args ...string) error {
		t.Fatal("non-follow logs must not stream — it must use the buffered runShellExec (Pitfall 1)")
		return nil
	}

	require.NoError(t, ComposeLogs(cfg.Name, cfg, "compose.yaml", "", false, 100))

	expected := []string{
		"sudo", "nerdctl", "compose",
		"-p", composeProjectNameFor(cfg.Name),
		"-f", "/home/testuser/workspace/compose.yaml",
		"--project-directory", "/home/testuser/workspace",
		"logs", "--tail", "100",
	}
	require.Equal(t, expected, captured,
		"non-follow logs with --tail must use the buffered exec, carry --tail 100, and omit -f and the empty service positional")
}

func TestComposeLogs_SurfacesExecErrorHostSide(t *testing.T) {
	routeShellOutputToShellExec(t)
	origExec, origStream := runShellExec, runShellStream
	t.Cleanup(func() { runShellExec, runShellStream = origExec, origStream })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")

	runShellExec = func(name string, args ...string) ([]byte, error) {
		if len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME" {
			return []byte("/home/testuser\n"), nil
		}
		return []byte("no compose file found"), fakeExitError(1)
	}
	runShellStream = func(name string, args ...string) error { return nil }

	err := ComposeLogs(cfg.Name, cfg, "compose.yaml", "", false, 0)
	require.Error(t, err, "a buffered logs failure must surface nerdctl's message host-side, not be swallowed (Pitfall 4)")
}

func TestComposeLogs_FollowSigintExitsClean(t *testing.T) {
	routeShellOutputToShellExec(t)
	origExec, origStream := runShellExec, runShellStream
	t.Cleanup(func() { runShellExec, runShellStream = origExec, origStream })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")

	runShellExec = composeGuestHomeExec(t)
	runShellStream = func(name string, args ...string) error { return fakeSignalError(t, syscall.SIGINT) }

	require.NoError(t, ComposeLogs(cfg.Name, cfg, "compose.yaml", "", true, 0),
		"Ctrl-C (SIGINT) of a followed log stream is the normal way to stop and must exit cleanly, never leak a raw signal error (WR-03)")
}

func TestComposeLogs_FollowFailureIsSilentExitError(t *testing.T) {
	routeShellOutputToShellExec(t)
	origExec, origStream := runShellExec, runShellStream
	t.Cleanup(func() { runShellExec, runShellStream = origExec, origStream })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")

	runShellExec = composeGuestHomeExec(t)
	runShellStream = func(name string, args ...string) error { return fakeExitError(7) }

	err := ComposeLogs(cfg.Name, cfg, "compose.yaml", "", true, 0)
	var silent *subprocess.SilentExitError
	require.True(t, errors.As(err, &silent),
		"a non-signal follow failure must become a SilentExitError so main prints no raw 'exit status N' (WR-03)")
	require.Equal(t, 7, silent.Code, "the child's exit code must be preserved")
}

func TestComposePs_ExecErrorIsSilentAfterStreamingOutput(t *testing.T) {
	routeShellOutputToShellExec(t)
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")

	var captured []string
	runShellExec = composeSubcommandExec(t, "ps", &captured, []byte("no compose file found"), fakeExitError(1))

	err := ComposePs(cfg.Name, cfg, "compose.yaml")
	var silent *subprocess.SilentExitError
	require.True(t, errors.As(err, &silent),
		"a failed ps already streamed nerdctl's message to stdout, so its error must be silent-with-code, not a raw exit status (WR-03)")
	require.Equal(t, 1, silent.Code)
}

func TestComposeRestart_ExecErrorIsSilentAfterStreamingOutput(t *testing.T) {
	routeShellOutputToShellExec(t)
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")

	var captured []string
	runShellExec = composeSubcommandExec(t, "restart", &captured, []byte("no running stack"), fakeExitError(1))

	err := ComposeRestart(cfg.Name, cfg, "compose.yaml", "")
	var silent *subprocess.SilentExitError
	require.True(t, errors.As(err, &silent),
		"a failed restart already streamed nerdctl's message, so its error must be silent-with-code (WR-03)")
	require.Equal(t, 1, silent.Code)
}

func composeSubcommandExec(t *testing.T, keyword string, captured *[]string, out []byte, cerr error) func(string, ...string) ([]byte, error) {
	t.Helper()
	return func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME":
			return []byte("/home/testuser\n"), nil
		case strings.Contains(joined, "compose") && strings.Contains(joined, keyword):
			*captured = args
			return out, cerr
		default:
			t.Fatalf("unexpected runShellExec args: %v", args)
			return nil, nil
		}
	}
}

func TestComposePs_ArgvPinsProjectAndFileNoExtraFlags(t *testing.T) {
	routeShellOutputToShellExec(t)
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")

	var captured []string
	runShellExec = composeSubcommandExec(t, "ps", &captured, []byte(""), nil)

	require.NoError(t, ComposePs(cfg.Name, cfg, "compose.yaml"))

	expected := []string{
		"sudo", "nerdctl", "compose",
		"-p", composeProjectNameFor(cfg.Name),
		"-f", "/home/testuser/workspace/compose.yaml",
		"--project-directory", "/home/testuser/workspace",
		"ps",
	}
	require.Equal(t, expected, captured,
		"ps must pin -p/-f/--project-directory and carry no flag beyond them")
}

func TestComposePs_SurfacesExecErrorHostSide(t *testing.T) {
	routeShellOutputToShellExec(t)
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")

	var captured []string
	runShellExec = composeSubcommandExec(t, "ps", &captured, []byte("no compose file found"), fakeExitError(1))

	err := ComposePs(cfg.Name, cfg, "compose.yaml")
	require.Error(t, err, "an empty/absent stack must surface nerdctl's message host-side, not be swallowed (Pitfall 4)")
}

func TestComposeRestart_EmptyServiceRestartsAll(t *testing.T) {
	routeShellOutputToShellExec(t)
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")

	var captured []string
	runShellExec = composeSubcommandExec(t, "restart", &captured, []byte(""), nil)

	require.NoError(t, ComposeRestart(cfg.Name, cfg, "compose.yaml", ""))

	expected := []string{
		"sudo", "nerdctl", "compose",
		"-p", composeProjectNameFor(cfg.Name),
		"-f", "/home/testuser/workspace/compose.yaml",
		"--project-directory", "/home/testuser/workspace",
		"restart",
	}
	require.Equal(t, expected, captured,
		"restart with no service must omit the positional so nerdctl restarts ALL services (COMPOSE-07)")
	require.Equal(t, "restart", captured[len(captured)-1], "the final argv element must be a bare restart")
}

func TestComposeRestart_NamedServiceAppendsPositional(t *testing.T) {
	routeShellOutputToShellExec(t)
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")

	var captured []string
	runShellExec = composeSubcommandExec(t, "restart", &captured, []byte(""), nil)

	require.NoError(t, ComposeRestart(cfg.Name, cfg, "compose.yaml", "db"))

	require.Equal(t, "db", captured[len(captured)-1], "a named service must append as the final positional")
	require.Equal(t, "restart", captured[len(captured)-2], "the service positional must immediately follow restart")
}

func TestComposeRestart_SurfacesExecErrorHostSide(t *testing.T) {
	routeShellOutputToShellExec(t)
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")

	var captured []string
	runShellExec = composeSubcommandExec(t, "restart", &captured, []byte("no running stack"), fakeExitError(1))

	err := ComposeRestart(cfg.Name, cfg, "compose.yaml", "")
	require.Error(t, err, "a restart against no running stack must surface nerdctl's message host-side (Pitfall 4)")
}

func writeComposeFile(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "compose.yaml")
	require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
	return p
}

func TestDesiredHostPorts_ShortLongIPAndSkippedForms(t *testing.T) {
	cases := []struct {
		name    string
		compose string
		want    []int
	}{
		{
			name:    "short host:container form yields the host port",
			compose: "services:\n  web:\n    image: nginx\n    ports:\n      - \"8080:80\"\n",
			want:    []int{8080},
		},
		{
			name:    "long mapping form reads the published key",
			compose: "services:\n  db:\n    image: postgres\n    ports:\n      - target: 5432\n        published: 5432\n",
			want:    []int{5432},
		},
		{
			name:    "ip:host:container form takes the middle host field",
			compose: "services:\n  web:\n    image: nginx\n    ports:\n      - \"127.0.0.1:8081:80\"\n",
			want:    []int{8081},
		},
		{
			name:    "protocol suffix is stripped before parsing the host port",
			compose: "services:\n  web:\n    image: nginx\n    ports:\n      - \"9090:90/tcp\"\n",
			want:    []int{9090},
		},
		{
			name:    "range host form is skipped without error",
			compose: "services:\n  web:\n    image: nginx\n    ports:\n      - \"8000-8010:80\"\n",
			want:    nil,
		},
		{
			name:    "env-interpolated host form is skipped without error",
			compose: "services:\n  web:\n    image: nginx\n    ports:\n      - \"${DB_PORT}:5432\"\n",
			want:    nil,
		},
		{
			name:    "container-only form publishes no fixed host port and is skipped",
			compose: "services:\n  web:\n    image: nginx\n    ports:\n      - \"80\"\n",
			want:    nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := desiredHostPorts(writeComposeFile(t, tc.compose), nil)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestDesiredHostPorts_MultipleServicesAreSortedAndDeduped(t *testing.T) {
	compose := "services:\n  web:\n    image: nginx\n    ports:\n      - \"8080:80\"\n  db:\n    image: postgres\n    ports:\n      - \"5432:5432\"\n"
	got, err := desiredHostPorts(writeComposeFile(t, compose), nil)
	require.NoError(t, err)
	require.Equal(t, []int{5432, 8080}, got,
		"desired host ports must be emitted in a deterministic (sorted-service) order for a stable first-collision report")
}

func TestValidateComposeServices_Contract(t *testing.T) {
	file := writeComposeFile(t, "services:\n  web:\n    image: nginx\n  api:\n    image: nginx\n")

	require.NoError(t, ValidateComposeServices(file, nil),
		"an empty request must be a no-op (backward-compat full-stack path)")
	require.NoError(t, ValidateComposeServices(file, []string{"web"}),
		"a declared service name must validate")

	err := ValidateComposeServices(file, []string{"nope"})
	require.EqualError(t, err, "bubble: error: no such service nope (available: api, web)",
		"an unknown service must fail with the contract naming the sorted available set")
}

func TestValidateComposeServices_RejectsFirstUnknownInOrder(t *testing.T) {
	file := writeComposeFile(t, "services:\n  web:\n    image: nginx\n  api:\n    image: nginx\n")
	err := ValidateComposeServices(file, []string{"web", "ghost", "api"})
	require.EqualError(t, err, "bubble: error: no such service ghost (available: api, web)",
		"the first unknown name in the requested order must be reported")
}

func parseComposeDoc(t *testing.T, body string) composeDoc {
	t.Helper()
	var doc composeDoc
	require.NoError(t, yaml.Unmarshal([]byte(body), &doc))
	return doc
}

func TestStartClosure_FormsAndCycles(t *testing.T) {
	cases := []struct {
		name string
		body string
		req  []string
		want []string
	}{
		{
			name: "short list form pulls the direct deps",
			body: "services:\n  web:\n    image: x\n    depends_on: [db, redis]\n  db:\n    image: x\n  redis:\n    image: x\n",
			req:  []string{"web"},
			want: []string{"db", "redis", "web"},
		},
		{
			name: "long map form pulls the dep keys",
			body: "services:\n  web:\n    image: x\n    depends_on:\n      db:\n        condition: service_healthy\n  db:\n    image: x\n",
			req:  []string{"web"},
			want: []string{"db", "web"},
		},
		{
			name: "transitive closure follows the chain",
			body: "services:\n  web:\n    image: x\n    depends_on: [api]\n  api:\n    image: x\n    depends_on: [db]\n  db:\n    image: x\n",
			req:  []string{"web"},
			want: []string{"api", "db", "web"},
		},
		{
			name: "cycle terminates",
			body: "services:\n  a:\n    image: x\n    depends_on: [b]\n  b:\n    image: x\n    depends_on: [a]\n",
			req:  []string{"a"},
			want: []string{"a", "b"},
		},
		{
			name: "self dependency terminates",
			body: "services:\n  a:\n    image: x\n    depends_on: [a]\n",
			req:  []string{"a"},
			want: []string{"a"},
		},
		{
			name: "undefined dep is skipped, not fatal",
			body: "services:\n  web:\n    image: x\n    depends_on: [ghost]\n",
			req:  []string{"web"},
			want: []string{"web"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			set := startClosure(parseComposeDoc(t, tc.body), tc.req)
			got := make([]string, 0, len(set))
			for name := range set {
				got = append(got, name)
			}
			sort.Strings(got)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestDependsOnNames_TwoForms(t *testing.T) {
	seq := parseComposeDoc(t, "services:\n  web:\n    image: x\n    depends_on: [db, redis]\n").Services["web"]
	require.Equal(t, []string{"db", "redis"}, dependsOnNames(seq.DependsOn))

	mapForm := parseComposeDoc(t, "services:\n  web:\n    image: x\n    depends_on:\n      db:\n        condition: service_healthy\n").Services["web"]
	require.Equal(t, []string{"db"}, dependsOnNames(mapForm.DependsOn))

	none := parseComposeDoc(t, "services:\n  web:\n    image: x\n").Services["web"]
	require.Nil(t, dependsOnNames(none.DependsOn))
}

func TestDesiredHostPorts_NarrowsToClosureWhenServicesGiven(t *testing.T) {
	compose := "services:\n" +
		"  web:\n    image: nginx\n    ports:\n      - \"8080:80\"\n    depends_on: [api]\n" +
		"  api:\n    image: nginx\n    ports:\n      - \"9090:90\"\n" +
		"  db:\n    image: postgres\n    ports:\n      - \"5432:5432\"\n"
	file := writeComposeFile(t, compose)

	got, err := desiredHostPorts(file, []string{"web"})
	require.NoError(t, err)
	require.Equal(t, []int{8080, 9090}, got,
		"only web's depends_on closure ports must be preflighted when service names are given")

	all, err := desiredHostPorts(file, nil)
	require.NoError(t, err)
	require.Equal(t, []int{5432, 8080, 9090}, all,
		"a nil service set must scan the whole file, byte-identical to today (backward-compat)")
}

func TestPreflightSharedPortCollision_IgnoresNonStartedServicePort(t *testing.T) {
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
	composePath := writeComposeFile(t, "services:\n  web:\n    image: nginx\n    ports:\n      - \"8080:80\"\n  db:\n    image: postgres\n    ports:\n      - \"5432:5432\"\n")

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte(`{"Ports":"0.0.0.0:5432->5432/tcp","Labels":"com.docker.compose.project=neighbor"}`), nil
	}

	require.NoError(t, preflightSharedPortCollision(SharedVMName, cfg, composePath, []string{"web"}),
		"a sibling holding the port of a NON-started service must not be a false conflict when only web is launched")
}

func TestPreflightSharedPortCollision_FullFileScanStillRefuses(t *testing.T) {
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
	composePath := writeComposeFile(t, "services:\n  web:\n    image: nginx\n    ports:\n      - \"8080:80\"\n  db:\n    image: postgres\n    ports:\n      - \"5432:5432\"\n")

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte(`{"Ports":"0.0.0.0:5432->5432/tcp","Labels":"com.docker.compose.project=neighbor"}`), nil
	}

	err := preflightSharedPortCollision(SharedVMName, cfg, composePath, nil)
	require.Error(t, err,
		"with no service names the whole-file scan must still refuse on any sibling-held published port (COMPOSE-10 guard unchanged)")
	require.Contains(t, err.Error(), "5432")
	require.Contains(t, err.Error(), "neighbor")
}

func TestParseRunningHostPorts_MapsPortToComposeProjectLabel(t *testing.T) {
	fixture := strings.Join([]string{
		`{"Ports":"0.0.0.0:5432->5432/tcp, :::5432->5432/tcp","Labels":"com.docker.compose.project=proja,com.docker.compose.service=db"}`,
		`{"Ports":"0.0.0.0:8080->80/tcp","Labels":"com.docker.compose.service=web,com.docker.compose.project=projb"}`,
		`{"Ports":"127.0.0.1:9000->9000/tcp","Labels":"com.docker.compose.project=projc"}`,
		`{"Ports":"","Labels":"com.docker.compose.project=projd"}`,
		``,
	}, "\n")

	got, err := parseRunningHostPorts(fixture)
	require.NoError(t, err)
	require.Equal(t, "proja", got[5432])
	require.Equal(t, "projb", got[8080])
	require.Equal(t, "projc", got[9000])
	require.NotContains(t, got, 0, "an unpublished container (empty Ports) must not register a host port")
	require.Len(t, got, 3)
}

func TestPreflightSharedPortCollision_NamesPortAndSibling(t *testing.T) {
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
	composePath := writeComposeFile(t, "services:\n  db:\n    image: postgres\n    ports:\n      - \"5432:5432\"\n")

	runShellExec = func(name string, args ...string) ([]byte, error) {
		require.Contains(t, strings.Join(args, " "), "nerdctl ps --format",
			"the preflight must enumerate running containers via nerdctl ps --format")
		return []byte(`{"Ports":"0.0.0.0:5432->5432/tcp","Labels":"com.docker.compose.project=neighbor"}`), nil
	}

	err := preflightSharedPortCollision(SharedVMName, cfg, composePath, nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "bubble: error:")
	require.Contains(t, err.Error(), "5432", "the collision error must name the conflicting host port")
	require.Contains(t, err.Error(), "neighbor", "the collision error must name the sibling project holding the port")
}

func TestPreflightSharedPortCollision_NoOverlapReturnsNil(t *testing.T) {
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
	composePath := writeComposeFile(t, "services:\n  db:\n    image: postgres\n    ports:\n      - \"5432:5432\"\n")

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte(`{"Ports":"0.0.0.0:6543->6543/tcp","Labels":"com.docker.compose.project=neighbor"}`), nil
	}

	require.NoError(t, preflightSharedPortCollision(SharedVMName, cfg, composePath, nil),
		"a desired port no sibling publishes must not be refused")
}

func TestPreflightSharedPortCollision_ExcludesOwnProject(t *testing.T) {
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })

	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
	composePath := writeComposeFile(t, "services:\n  db:\n    image: postgres\n    ports:\n      - \"5432:5432\"\n")

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte(fmt.Sprintf(`{"Ports":"0.0.0.0:5432->5432/tcp","Labels":"com.docker.compose.project=%s"}`, composeProjectNameFor(cfg.Name))), nil
	}

	require.NoError(t, preflightSharedPortCollision(SharedVMName, cfg, composePath, nil),
		"a port held by this project's own -p (e.g. a prior up of the same stack) must never count as a sibling collision")
}

func TestResolveComposeFile_MinimalPickAndExplicit(t *testing.T) {
	t.Run("picks the first existing candidate", func(t *testing.T) {
		cwd := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(cwd, "docker-compose.yml"), []byte("services: {}\n"), 0o644))

		got, err := resolveComposeFile(cwd, "")
		require.NoError(t, err)
		require.Equal(t, filepath.Join(cwd, "docker-compose.yml"), got)
	})

	t.Run("explicit -f is validated and returned", func(t *testing.T) {
		cwd := t.TempDir()
		explicit := filepath.Join(cwd, "custom.yml")
		require.NoError(t, os.WriteFile(explicit, []byte("services: {}\n"), 0o644))

		got, err := resolveComposeFile(cwd, "custom.yml")
		require.NoError(t, err)
		require.Equal(t, explicit, got)
	})

	t.Run("explicit -f missing errors", func(t *testing.T) {
		cwd := t.TempDir()
		_, err := resolveComposeFile(cwd, "nope.yml")
		require.Error(t, err)
	})

	t.Run("no compose file errors", func(t *testing.T) {
		cwd := t.TempDir()
		_, err := resolveComposeFile(cwd, "")
		require.Error(t, err)
	})
}

func TestResolveComposeFile_RejectsOutsideProjectDir(t *testing.T) {
	t.Run("absolute -f outside cwd is rejected", func(t *testing.T) {
		cwd := t.TempDir()
		outside := t.TempDir()
		explicit := filepath.Join(outside, "compose.yaml")
		require.NoError(t, os.WriteFile(explicit, []byte("services: {}\n"), 0o644))

		_, err := resolveComposeFile(cwd, explicit)
		require.Error(t, err, "an existing compose file outside the project dir must be rejected host-side (WR-02)")
		require.Contains(t, err.Error(), "must live inside the project directory")
	})

	t.Run("relative -f escaping cwd is rejected", func(t *testing.T) {
		parent := t.TempDir()
		cwd := filepath.Join(parent, "proj")
		other := filepath.Join(parent, "other")
		require.NoError(t, os.MkdirAll(cwd, 0o755))
		require.NoError(t, os.MkdirAll(other, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(other, "compose.yaml"), []byte("services: {}\n"), 0o644))

		_, err := resolveComposeFile(cwd, "../other/compose.yaml")
		require.Error(t, err, "a -f path that resolves outside cwd must be rejected before deriving a broken VM path (WR-02)")
		require.Contains(t, err.Error(), "must live inside the project directory")
	})
}

func TestResolveComposeFile_PrecedenceAndAmbiguity(t *testing.T) {
	t.Run("compose.yaml wins over docker-compose.yml", func(t *testing.T) {
		cwd := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(cwd, "compose.yaml"), []byte("services: {}\n"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(cwd, "docker-compose.yml"), []byte("services: {}\n"), 0o644))

		got, err := resolveComposeFile(cwd, "")
		require.NoError(t, err)
		require.Equal(t, filepath.Join(cwd, "compose.yaml"), got, "compose.yaml has highest precedence")
	})

	t.Run("compose.yaml AND compose.yml is the sole ambiguity error naming both", func(t *testing.T) {
		cwd := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(cwd, "compose.yaml"), []byte("services: {}\n"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(cwd, "compose.yml"), []byte("services: {}\n"), 0o644))

		_, err := resolveComposeFile(cwd, "")
		require.Error(t, err)
		require.Contains(t, err.Error(), "compose.yaml")
		require.Contains(t, err.Error(), "compose.yml")
	})

	t.Run("explicit -f overrides the compose.yaml+compose.yml ambiguity", func(t *testing.T) {
		cwd := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(cwd, "compose.yaml"), []byte("services: {}\n"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(cwd, "compose.yml"), []byte("services: {}\n"), 0o644))
		explicit := filepath.Join(cwd, "pick.yml")
		require.NoError(t, os.WriteFile(explicit, []byte("services: {}\n"), 0o644))

		got, err := resolveComposeFile(cwd, "pick.yml")
		require.NoError(t, err)
		require.Equal(t, explicit, got, "-f overrides everything, including the ambiguity error")
	})
}

const preflightOffenderCompose = `services:
  api:
    build: .
    env_file:
      - .env.missing
  db:
    image: postgres
    volumes:
      - pgdata:/var/lib/postgresql/data
      - ../escape:/x
      - ./data:/y
volumes:
  pgdata:
`

func TestComposePreflight_AggregatesEveryOffenderButNotNamedVolume(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(cwd, "data"), 0o755))
	composePath := filepath.Join(cwd, "compose.yaml")
	require.NoError(t, os.WriteFile(composePath, []byte(preflightOffenderCompose), 0o644))

	err := runComposePreflight(cwd, composePath)
	require.Error(t, err)

	msg := err.Error()
	require.Contains(t, msg, "uses build:", "a build: directive must be flagged")
	require.Contains(t, msg, "../escape", "an escaping relative bind must be flagged")
	require.Contains(t, msg, ".env.missing", "a missing env_file must be flagged")
	require.NotContains(t, msg, "pgdata", "a named-volume reference must NOT be flagged")
	require.NotContains(t, msg, "./data", "an existing in-workspace relative bind must NOT be flagged")
	require.Contains(t, msg, "→ fix compose file and retry", "the checklist must close with the fix hint")
}

const anonymousVolumeCompose = `services:
  db:
    image: postgres
    volumes:
      - /var/lib/postgresql/data
      - /data
      - pgdata:/var/lib/postgresql/data
      - ./local:/app
volumes:
  pgdata:
`

func TestComposePreflight_AnonymousAndNamedVolumesPass(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(cwd, "local"), 0o755))
	composePath := filepath.Join(cwd, "compose.yaml")
	require.NoError(t, os.WriteFile(composePath, []byte(anonymousVolumeCompose), 0o644))

	require.NoError(t, runComposePreflight(cwd, composePath),
		"colonless anonymous volumes and named-volume references are not host binds and must not be rejected (CR-01)")
}

func TestComposePreflight_ColonBearingBindsStillRejected(t *testing.T) {
	cwd := t.TempDir()
	composePath := filepath.Join(cwd, "compose.yaml")
	compose := "services:\n  db:\n    image: postgres\n    volumes:\n      - ../escape:/app\n      - /etc/passwd:/app\n"
	require.NoError(t, os.WriteFile(composePath, []byte(compose), 0o644))

	err := runComposePreflight(cwd, composePath)
	require.Error(t, err)
	require.Contains(t, err.Error(), "../escape", "an escaping relative bind must still be flagged")
	require.Contains(t, err.Error(), "/etc/passwd", "an absolute host bind must still be flagged")
}

func TestComposePreflight_BuildMapFormFlagged(t *testing.T) {
	cwd := t.TempDir()
	composePath := filepath.Join(cwd, "compose.yaml")
	require.NoError(t, os.WriteFile(composePath, []byte("services:\n  api:\n    build:\n      context: .\n"), 0o644))

	err := runComposePreflight(cwd, composePath)
	require.Error(t, err)
	require.Contains(t, err.Error(), "uses build:", "the {context:} map form of build: must also be flagged")
}

func TestComposePreflight_EnvFileMapFormEscapeFlagged(t *testing.T) {
	cwd := t.TempDir()
	composePath := filepath.Join(cwd, "compose.yaml")
	compose := "services:\n  api:\n    image: nginx\n    env_file:\n      - path: ../secrets/.env\n        required: false\n"
	require.NoError(t, os.WriteFile(composePath, []byte(compose), 0o644))

	err := runComposePreflight(cwd, composePath)
	require.Error(t, err, "the list-of-maps env_file form must not bypass the path-escape preflight (WR-01)")
	require.Contains(t, err.Error(), "../secrets/.env", "the escaping env_file path from the map form must be flagged")
}

func TestComposePreflight_CleanFilePasses(t *testing.T) {
	cwd := t.TempDir()
	composePath := filepath.Join(cwd, "compose.yaml")
	require.NoError(t, os.WriteFile(composePath, []byte("services:\n  api:\n    image: nginx\n    volumes:\n      - data:/x\nvolumes:\n  data:\n"), 0o644))

	require.NoError(t, runComposePreflight(cwd, composePath))
}

func TestComposePreflight_NeverInvokesRunShellExec(t *testing.T) {
	origShell := runShellExec
	t.Cleanup(func() { runShellExec = origShell })

	var invoked bool
	runShellExec = func(name string, args ...string) ([]byte, error) {
		invoked = true
		return nil, nil
	}

	cwd := t.TempDir()
	composePath := filepath.Join(cwd, "compose.yaml")
	require.NoError(t, os.WriteFile(composePath, []byte("services:\n  api:\n    build: .\n"), 0o644))

	err := runComposePreflight(cwd, composePath)
	require.Error(t, err)
	require.False(t, invoked, "preflight must run host-side before any VM work — no runShellExec")
}
