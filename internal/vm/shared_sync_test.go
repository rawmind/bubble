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

	err := syncWorkspace(SharedVMName, cfg, t.TempDir())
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

func TestDefaultSyncDoesNotUseRsyncPush(t *testing.T) {
	origExec := runShellExec
	origPush := runRsyncPush
	t.Cleanup(func() {
		runShellExec = origExec
		runRsyncPush = origPush
	})

	cfg := sharedSyncTestConfig(t, "bubble-default-2222222222222222")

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
	runRsyncPush = func(args ...string) ([]byte, error) {
		t.Fatal("default mode must not call runRsyncPush")
		return nil, nil
	}

	err := syncWorkspace(cfg.Name, cfg, t.TempDir())
	require.NoError(t, err)
	require.True(t, sawInVMRsync, "default mode must run the in-VM sudo rsync")
}
