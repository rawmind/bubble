package vm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"bubble/internal/config"

	"github.com/stretchr/testify/require"
)

func sharedSyncTestConfig(t *testing.T, name string) config.Config {
	t.Helper()
	sandboxDir := t.TempDir()
	cfg := config.Config{
		MainRepo:       "proj",
		Name:           name,
		SandboxDir:     sandboxDir,
		ContainerdUser: "wanderer",
	}
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))
	return cfg
}

func stageFakeLimaSSHConfig(t *testing.T, vmName string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".lima", vmName)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ssh.config"), []byte("Host lima-"+vmName+"\n  Port 2222\n"), 0o644))
}

func TestSharedSyncUsesRsyncPushWithTransport(t *testing.T) {
	routeShellOutputToShellExec(t)
	origExec := runShellExec
	origPush := runRsyncPush
	t.Cleanup(func() {
		runShellExec = origExec
		runRsyncPush = origPush
	})

	stageFakeLimaSSHConfig(t, SharedVMName)
	cfg := sharedSyncTestConfig(t, "bubble-alpha-1111111111111111")

	runShellExec = func(name string, args ...string) ([]byte, error) {
		if len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME" {
			return []byte("/home/lima\n"), nil
		}
		return []byte(""), nil
	}

	var pushArgs []string
	pushCalled := false
	runRsyncPush = func(args ...string) ([]byte, error) {
		pushCalled = true
		pushArgs = args
		return []byte(""), nil
	}

	err := syncWorkspace(workspaceLock{}, SharedVMName, cfg, t.TempDir())
	require.NoError(t, err)
	require.True(t, pushCalled, "shared mode must push over host rsync")

	dest := pushArgs[len(pushArgs)-1]
	require.Equal(t, "lima-"+SharedVMName+":/home/lima/workspace/bubble-alpha-1111111111111111/", dest)

	require.Contains(t, pushArgs, "--delete")
	require.Contains(t, pushArgs, "--delete-excluded")
	require.NotContains(t, pushArgs, "rsync", "argv[0] rsync must be stripped; host rsync is exec'd directly")

	eIdx := indexOf(pushArgs, "-e")
	require.NotEqual(t, -1, eIdx, "transport flag -e must be present")
	require.True(t, strings.HasPrefix(pushArgs[eIdx+1], "ssh -F "), "transport must be ssh -F <staged path>")
	require.True(t, strings.HasSuffix(pushArgs[eIdx+1], filepath.Join(cfg.SandboxDir, "ssh.config")),
		"staged ssh.config must live under the space-free SandboxDir")
}

func captureSharedSyncDest(t *testing.T, cfg config.Config, projectDir string) []string {
	routeShellOutputToShellExec(t)
	t.Helper()
	origExec := runShellExec
	origPush := runRsyncPush
	t.Cleanup(func() {
		runShellExec = origExec
		runRsyncPush = origPush
	})

	runShellExec = func(name string, args ...string) ([]byte, error) {
		if len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME" {
			return []byte("/home/lima\n"), nil
		}
		return []byte(""), nil
	}
	var captured []string
	runRsyncPush = func(args ...string) ([]byte, error) {
		captured = args
		return []byte(""), nil
	}

	require.NoError(t, syncWorkspace(workspaceLock{}, SharedVMName, cfg, projectDir))
	return captured
}

func TestSharedSyncDestIsPerProjectSubdir(t *testing.T) {
	stageFakeLimaSSHConfig(t, SharedVMName)
	cfgA := sharedSyncTestConfig(t, "bubble-alpha-1111111111111111")
	cfgB := sharedSyncTestConfig(t, "bubble-beta-2222222222222222")

	argsA := captureSharedSyncDest(t, cfgA, t.TempDir())
	argsB := captureSharedSyncDest(t, cfgB, t.TempDir())

	destA := argsA[len(argsA)-1]
	destB := argsB[len(argsB)-1]

	require.Equal(t, "lima-"+SharedVMName+":/home/lima/workspace/bubble-alpha-1111111111111111/", destA)
	require.Equal(t, "lima-"+SharedVMName+":/home/lima/workspace/bubble-beta-2222222222222222/", destB)
	require.NotEqual(t, destA, destB, "distinct projects must never share a workspace dest")
}

func TestSharedSyncPreservesFiltersAndDelete(t *testing.T) {
	stageFakeLimaSSHConfig(t, SharedVMName)
	cfg := sharedSyncTestConfig(t, "bubble-alpha-1111111111111111")

	projectDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(projectDir, BubbleIgnoreFileName), []byte("node_modules/\n!keep.txt\n"), 0o644))

	args := captureSharedSyncDest(t, cfg, projectDir)

	require.Contains(t, args, "--delete")
	require.Contains(t, args, "--delete-excluded")
	require.Contains(t, args, "--exclude")
	require.Contains(t, args, "node_modules/")
	require.Contains(t, args, "--include")
	require.Contains(t, args, "keep.txt")
}

func TestSharedSyncNoVMLifecycleCalls(t *testing.T) {
	origCreate := runCreate
	origStart := runStart
	t.Cleanup(func() {
		runCreate = origCreate
		runStart = origStart
	})

	createCalls := 0
	startCalls := 0
	runCreate = func(name string, yamlDoc []byte) ([]byte, error) {
		createCalls++
		return []byte(""), nil
	}
	runStart = func(name, timeout string) ([]byte, error) {
		startCalls++
		return []byte(""), nil
	}

	stageFakeLimaSSHConfig(t, SharedVMName)
	cfg := sharedSyncTestConfig(t, "bubble-alpha-1111111111111111")
	_ = captureSharedSyncDest(t, cfg, t.TempDir())

	require.Equal(t, 0, createCalls, "shared sync must not create a VM")
	require.Equal(t, 0, startCalls, "shared sync must not start a VM")
}

func TestSharedSyncEmptyProjectCreatesWorkspace(t *testing.T) {
	routeShellOutputToShellExec(t)
	origExec := runShellExec
	origPush := runRsyncPush
	t.Cleanup(func() {
		runShellExec = origExec
		runRsyncPush = origPush
	})

	stageFakeLimaSSHConfig(t, SharedVMName)
	cfg := sharedSyncTestConfig(t, "bubble-alpha-1111111111111111")

	var mkdirDest string
	runShellExec = func(name string, args ...string) ([]byte, error) {
		switch {
		case len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME":
			return []byte("/home/lima\n"), nil
		case len(args) >= 3 && args[0] == "mkdir" && args[1] == "-p":
			mkdirDest = args[2]
			return []byte(""), nil
		default:
			return []byte(""), nil
		}
	}
	runRsyncPush = func(args ...string) ([]byte, error) {
		return []byte(""), nil
	}

	err := syncWorkspace(workspaceLock{}, SharedVMName, cfg, t.TempDir())
	require.NoError(t, err)
	require.Equal(t, "/home/lima/workspace/bubble-alpha-1111111111111111", mkdirDest,
		"the per-project workspace subdir must be created even with no files to push")
}

func TestSharedSyncRunsReceivingRsyncAsRoot(t *testing.T) {
	stageFakeLimaSSHConfig(t, SharedVMName)
	cfg := sharedSyncTestConfig(t, "bubble-alpha-1111111111111111")

	projectDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(projectDir, BubbleIgnoreFileName), []byte("node_modules/\n!keep.txt\n"), 0o644))

	args := captureSharedSyncDest(t, cfg, projectDir)

	require.Contains(t, args, "--rsync-path=sudo rsync",
		"shared mode must run the receiving rsync as root so it can set times/attrs on container-uid-owned files")

	require.Contains(t, args, "--delete")
	require.Contains(t, args, "--delete-excluded")
	require.Contains(t, args, "--exclude")
	require.Contains(t, args, "node_modules/")
	require.Contains(t, args, "--include")
	require.Contains(t, args, "keep.txt")

	rpIdx := indexOf(args, "--rsync-path=sudo rsync")
	require.Less(t, rpIdx, len(args)-2, "--rsync-path must precede the source and dest operands")
}

func TestDefaultSyncUsesRsyncPathOverride(t *testing.T) {
	routeShellOutputToShellExec(t)
	origExec := runShellExec
	origPush := runRsyncPush
	t.Cleanup(func() {
		runShellExec = origExec
		runRsyncPush = origPush
	})

	cfg := sharedSyncTestConfig(t, "bubble-default-2222222222222222")
	stageFakeLimaSSHConfig(t, cfg.Name)

	runShellExec = func(name string, args ...string) ([]byte, error) {
		if len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME" {
			return []byte("/home/lima\n"), nil
		}
		return []byte(""), nil
	}

	var pushArgs []string
	runRsyncPush = func(args ...string) ([]byte, error) {
		pushArgs = args
		return []byte(""), nil
	}

	require.NoError(t, syncWorkspace(workspaceLock{}, cfg.Name, cfg, t.TempDir()))
	require.Contains(t, pushArgs, "--rsync-path=sudo rsync",
		"per-project mode now pushes over host rsync and must run the receiving rsync as root via the transport override so owner-only files are read as the host user")

	eIdx := indexOf(pushArgs, "-e")
	require.NotEqual(t, -1, eIdx, "transport flag -e must be present")
	require.True(t, strings.HasPrefix(pushArgs[eIdx+1], "ssh -F "), "transport must be ssh -F <staged path>")
}

func TestDefaultSyncUsesRsyncPush(t *testing.T) {
	routeShellOutputToShellExec(t)
	origExec := runShellExec
	origPush := runRsyncPush
	t.Cleanup(func() {
		runShellExec = origExec
		runRsyncPush = origPush
	})

	cfg := sharedSyncTestConfig(t, "bubble-default-2222222222222222")
	stageFakeLimaSSHConfig(t, cfg.Name)

	var sawInVMRsync bool
	runShellExec = func(name string, args ...string) ([]byte, error) {
		switch {
		case len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME":
			return []byte("/home/lima\n"), nil
		case len(args) >= 2 && args[0] == "sudo" && args[1] == "rsync":
			sawInVMRsync = true
			return []byte(""), nil
		default:
			return []byte(""), nil
		}
	}

	var pushCalled bool
	runRsyncPush = func(args ...string) ([]byte, error) {
		pushCalled = true
		return []byte(""), nil
	}

	err := syncWorkspace(workspaceLock{}, cfg.Name, cfg, t.TempDir())
	require.NoError(t, err)
	require.True(t, pushCalled, "per-project mode now pushes over host rsync")
	require.False(t, sawInVMRsync, "per-project mode must no longer run the in-VM sudo rsync")
}
