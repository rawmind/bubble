package vm

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"bubble/internal/config"
	"bubble/internal/logging"
	"bubble/internal/network"
	"bubble/internal/preset"
	"bubble/internal/subprocess"

	"github.com/stretchr/testify/require"
	"golang.org/x/term"
)

func indexOf(order []string, want string) int {
	for i, v := range order {
		if v == want {
			return i
		}
	}
	return -1
}

func buildContainerRunArgsTestConfig(t *testing.T, name, user string) config.Config {
	t.Helper()
	cfg := bareRunArgsTestConfig(t, name, user)
	cfg.Presets = []preset.Preset{
		preset.New("cursor-ish", []preset.Mount{
			{Path: ".cursor", Kind: "dir", Mode: "0700"},
			{Path: ".config/cursor", Kind: "dir", Mode: "0700"},
		}, nil, "echo cursor", "", "cursor-ish", []byte("name: cursor-ish\n")),
		preset.New("claude-ish", []preset.Mount{
			{Path: ".claude", Kind: "dir", Mode: "0700"},
			{Path: ".claude.json", Kind: "file", Mode: "0600", Init: "{}"},
		}, nil, "echo claude", "", "claude-ish", []byte("name: claude-ish\n")),
	}
	return cfg
}

func mustRunArgs(t *testing.T, vmName, vmWorkspacePath string, cfg config.Config, terminalEnv []string, networkName string) []string {
	t.Helper()
	args, err := buildContainerRunArgs(vmName, vmWorkspacePath, cfg, terminalEnv, networkName, "bubble-x-shell-abc")
	require.NoError(t, err)
	return args
}

func TestBuildContainerRunArgs_MountSetErrorAborts(t *testing.T) {
	cfg := config.Config{MainRepo: "proj", Name: "bubble-x", SandboxDir: t.TempDir(), ContainerdUser: "wanderer"}
	cfg.Presets = []preset.Preset{
		preset.New("claude-ish", []preset.Mount{
			{Path: ".claude", Kind: "dir", Mode: "0700"},
		}, nil, "echo claude", "", "claude-ish", []byte("name: claude-ish\n")),
	}

	args, err := buildContainerRunArgs("bubble-x", "/home/vmuser/workspace", cfg, nil, "", "bubble-x-shell-abc")

	require.Error(t, err, "a mount set that cannot be built must abort the launch, not degrade it")
	require.Nil(t, args, "no argv may be returned — an argv missing its -v entries is the half-provisioned sandbox this guards against")
	require.Contains(t, err.Error(), "bubble: error:")
}

func bareRunArgsTestConfig(t *testing.T, name, user string) config.Config {
	t.Helper()
	cfg := config.Config{MainRepo: "proj", Name: name, SandboxDir: t.TempDir(), ContainerdUser: user}
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))
	return cfg
}

func TestBuildContainerRunArgs_BareDefault(t *testing.T) {
	cfg := bareRunArgsTestConfig(t, "bubble-x", "wanderer")
	args := mustRunArgs(t, "bubble-x", "/home/vmuser/workspace", cfg, nil, "")

	require.Equal(t, []string{
		"shell", "bubble-x", "--",
		"sudo", "nerdctl", "run", "--rm", "-it", "--detach-keys", unusedDetachKeys, "--name", "bubble-x-shell-abc",
		"--runtime", "runsc",
		"--security-opt=no-new-privileges",
		"--user", "wanderer",
		"-e", "BUBBLE_DIR=/home/wanderer/bubble/proj",
		"-v", "/home/vmuser/workspace:/home/wanderer/bubble/proj",
		"-w", "/home/wanderer/bubble/proj",
		"--label", "bubble.session=bubble-x",
		"bubble-agent",
		"bash", "-l",
	}, args, "a sandbox with no preset gets the workspace mount and nothing else")

	for _, a := range args {
		require.NotContains(t, a, ".claude", "no credential mount may appear without a preset")
		require.NotContains(t, a, ".cursor")
	}
	require.Equal(t, 1, countOccurrences(args, "-v"), "exactly one -v: the workspace")
}

func countOccurrences(args []string, want string) int {
	n := 0
	for _, a := range args {
		if a == want {
			n++
		}
	}
	return n
}

func TestRunContainerShell_MutesStderrAroundRawModeWindow(t *testing.T) {
	routeShellOutputToShellExec(t)
	origExec := runShellExec
	origExecCommand := execCommand
	origMakeRaw := termMakeRaw
	origRestore := termRestore
	origMute := muteStderr
	origUnmute := unmuteStderr
	t.Cleanup(func() {
		runShellExec = origExec
		execCommand = origExecCommand
		termMakeRaw = origMakeRaw
		termRestore = origRestore
		muteStderr = origMute
		unmuteStderr = origUnmute
	})

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("/home/testuser\n"), nil
	}
	cfg := config.Config{MainRepo: "proj", Name: "bubble-testshell-0000000000000000", ContainerdUser: "wanderer"}
	execCommand = func(name string, arg ...string) *exec.Cmd {
		return exec.Command("sh", "-c", "exit 0")
	}

	var order []string
	muteStderr = func() { order = append(order, "mute") }
	unmuteStderr = func() { order = append(order, "unmute") }
	termMakeRaw = func(fd int) (*term.State, error) {
		order = append(order, "makeRaw")
		return nil, nil
	}
	termRestore = func(fd int, oldState *term.State) error {
		order = append(order, "restore")
		return nil
	}

	t.Setenv("HOME", t.TempDir())

	err := runContainerShell("bubble-testshell-0000000000000000", cfg, "", strings.NewReader(""), io.Discard, io.Discard)
	require.NoError(t, err)

	require.NotEqual(t, -1, indexOf(order, "mute"))
	require.NotEqual(t, -1, indexOf(order, "makeRaw"))
	require.NotEqual(t, -1, indexOf(order, "restore"))
	require.NotEqual(t, -1, indexOf(order, "unmute"))
	require.Less(t, indexOf(order, "mute"), indexOf(order, "makeRaw"), "MuteStderr must be called before term.MakeRaw")
	require.Greater(t, indexOf(order, "unmute"), indexOf(order, "restore"), "UnmuteStderr must run after term.Restore (LIFO defer)")
}

func TestRunContainerShell_LogsArgvAtDebug(t *testing.T) {
	routeShellOutputToShellExec(t)
	origExec := runShellExec
	origExecCommand := execCommand
	origMakeRaw := termMakeRaw
	origRestore := termRestore
	t.Cleanup(func() {
		runShellExec = origExec
		execCommand = origExecCommand
		termMakeRaw = origMakeRaw
		termRestore = origRestore
		_ = logging.Close()
		logging.Init()
	})

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("/home/testuser\n"), nil
	}
	cfg := config.Config{MainRepo: "proj", Name: "bubble-testshell-0000000000000000", ContainerdUser: "wanderer"}
	execCommand = func(name string, arg ...string) *exec.Cmd {
		return exec.Command("sh", "-c", "exit 0")
	}
	termMakeRaw = func(fd int) (*term.State, error) { return nil, nil }
	termRestore = func(fd int, oldState *term.State) error { return nil }

	logPath := filepath.Join(t.TempDir(), "bubble.log")
	t.Setenv("BUBBLE_LOG_LEVEL", "debug")
	t.Setenv("HOME", t.TempDir())
	logging.Init()
	require.NoError(t, logging.AttachFile(logPath))
	logging.MuteStderr()

	err := runContainerShell("bubble-testshell-0000000000000000", cfg, "", strings.NewReader(""), io.Discard, io.Discard)
	require.NoError(t, err)
	require.NoError(t, logging.Close())

	content, err := os.ReadFile(logPath)
	require.NoError(t, err)
	require.Contains(t, string(content), "msg=exec")
	require.Contains(t, string(content), "exit 0")
}

func TestBuildContainerRunArgs_OrderAndFlags(t *testing.T) {
	cfg := buildContainerRunArgsTestConfig(t, "bubble-x", "wanderer")
	args := mustRunArgs(t, "bubble-x", "/home/vmuser/workspace", cfg, nil, "")

	require.Equal(t, []string{
		"shell", "bubble-x", "--",
		"sudo", "nerdctl", "run", "--rm", "-it", "--detach-keys", unusedDetachKeys, "--name", "bubble-x-shell-abc",
		"--runtime", "runsc",
		"--security-opt=no-new-privileges",
		"--user", "wanderer",
		"-v", "/home/wanderer/.cursor:/home/wanderer/.cursor",
		"-v", "/home/wanderer/.config/cursor:/home/wanderer/.config/cursor",
		"-v", "/home/wanderer/.claude:/home/wanderer/.claude",
		"-v", "/home/wanderer/.claude.json:/home/wanderer/.claude.json",
		"-e", "BUBBLE_DIR=/home/wanderer/bubble/proj",
		"-v", "/home/vmuser/workspace:/home/wanderer/bubble/proj",
		"-w", "/home/wanderer/bubble/proj",
		"--label", "bubble.session=bubble-x",
		"bubble-agent",
		"bash", "-l",
	}, args)
}

func TestBuildContainerRunArgs_AppendsNetworkFlagWhenSet(t *testing.T) {
	cfg := buildContainerRunArgsTestConfig(t, "bubble-x", "wanderer")
	args := mustRunArgs(t, "bubble-x", "/home/vmuser/workspace", cfg, nil, "bubble-foo_default")

	idx := indexOf(args, "--network")
	require.NotEqual(t, -1, idx, "argv must contain a --network flag when a network name is set")
	require.Equal(t, "bubble-foo_default", args[idx+1], "the network name must immediately follow --network")

	for _, a := range args {
		require.NotEqual(t, "--network=host", a, "attach must never use host networking")
	}
}

func TestBuildContainerRunArgs_OmitsNetworkFlagWhenEmpty(t *testing.T) {
	cfg := buildContainerRunArgsTestConfig(t, "bubble-x", "wanderer")
	args := mustRunArgs(t, "bubble-x", "/home/vmuser/workspace", cfg, nil, "")

	require.NotContains(t, args, "--network")
	require.Equal(t, []string{
		"shell", "bubble-x", "--",
		"sudo", "nerdctl", "run", "--rm", "-it", "--detach-keys", unusedDetachKeys, "--name", "bubble-x-shell-abc",
		"--runtime", "runsc",
		"--security-opt=no-new-privileges",
		"--user", "wanderer",
		"-v", "/home/wanderer/.cursor:/home/wanderer/.cursor",
		"-v", "/home/wanderer/.config/cursor:/home/wanderer/.config/cursor",
		"-v", "/home/wanderer/.claude:/home/wanderer/.claude",
		"-v", "/home/wanderer/.claude.json:/home/wanderer/.claude.json",
		"-e", "BUBBLE_DIR=/home/wanderer/bubble/proj",
		"-v", "/home/vmuser/workspace:/home/wanderer/bubble/proj",
		"-w", "/home/wanderer/bubble/proj",
		"--label", "bubble.session=bubble-x",
		"bubble-agent",
		"bash", "-l",
	}, args, "an empty networkName must yield the pre-change default argv byte-for-byte")
}

func TestResolveShellNetwork_ExplicitFlagEnsuresNetworkAndReturnsName(t *testing.T) {
	routeShellOutputToShellExec(t)
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	var order []string
	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "network inspect"):
			order = append(order, "inspect")
			return []byte("no such object"), fakeExitError(1)
		case strings.Contains(joined, "network create"):
			order = append(order, "create")
			return nil, nil
		case strings.Contains(joined, "network connect"):
			order = append(order, "connect")
			return nil, nil
		case strings.Contains(joined, "sudo cat"):
			order = append(order, "cat")
			return []byte(unpatchedConflist), nil
		case strings.Contains(joined, "sudo cp"):
			order = append(order, "cp")
			return nil, nil
		default:
			return nil, nil
		}
	}
	runCopy = func(src, dst string) ([]byte, error) {
		order = append(order, "copy")
		return nil, nil
	}

	name, err := resolveShellNetwork("bubble-foo-0000000000000000", config.Config{}, "bubble-foo_default")
	require.NoError(t, err)
	require.Equal(t, "bubble-foo_default", name, "the explicit path returns the requested network name")
	require.Equal(t, []string{"inspect", "create", "cat", "copy", "cp"}, order,
		"an explicit --network must EnsureNetwork (inspect->create->loopback patch)")
	require.NotContains(t, order, "connect", "attach is via run-time --network, never nerdctl network connect")
}

func TestResolveShellNetwork_AutoJoinExistingPatchesNeverCreates(t *testing.T) {
	routeShellOutputToShellExec(t)
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	var order []string
	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "network inspect"):
			order = append(order, "inspect")
			return []byte("[{}]"), nil
		case strings.Contains(joined, "network create"):
			order = append(order, "create")
			return nil, nil
		case strings.Contains(joined, "sudo cat"):
			order = append(order, "cat")
			return []byte(unpatchedConflist), nil
		case strings.Contains(joined, "sudo cp"):
			order = append(order, "cp")
			return nil, nil
		default:
			return nil, nil
		}
	}
	runCopy = func(src, dst string) ([]byte, error) {
		order = append(order, "copy")
		return nil, nil
	}

	cfg := config.Config{MainRepo: "proj", Name: "bubble-foo-0000000000000000"}
	name, err := resolveShellNetwork("bubble-foo-0000000000000000", cfg, "")
	require.NoError(t, err)
	require.Equal(t, network.ComposeNetwork(cfg.Name), name, "auto-join returns the derived project network name")
	require.Equal(t, []string{"inspect", "cat", "copy", "cp"}, order,
		"an existing derived network is inspected then loopback-patched")
	require.NotContains(t, order, "create", "auto-join must patch-but-never-create")
}

func TestResolveShellNetwork_AutoJoinMissingReturnsEmpty(t *testing.T) {
	routeShellOutputToShellExec(t)
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	var order []string
	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "network inspect"):
			order = append(order, "inspect")
			return []byte("no such object"), fakeExitError(1)
		case strings.Contains(joined, "network create"):
			order = append(order, "create")
			return nil, nil
		case strings.Contains(joined, "sudo cat"):
			order = append(order, "cat")
			return []byte(unpatchedConflist), nil
		case strings.Contains(joined, "sudo cp"):
			order = append(order, "cp")
			return nil, nil
		default:
			return nil, nil
		}
	}
	runCopy = func(src, dst string) ([]byte, error) {
		order = append(order, "copy")
		return nil, nil
	}

	cfg := config.Config{MainRepo: "proj", Name: "bubble-foo-0000000000000000"}
	name, err := resolveShellNetwork("bubble-foo-0000000000000000", cfg, "")
	require.NoError(t, err)
	require.Equal(t, "", name, "a missing derived network yields a plain shell (empty name)")
	require.Equal(t, []string{"inspect"}, order, "the missing path only inspects, then bails")
	require.NotContains(t, order, "create")
	require.NotContains(t, order, "cat")
	require.NotContains(t, order, "copy")
	require.NotContains(t, order, "cp")
}

func TestAnnounceNetworkAttach(t *testing.T) {
	var buf bytes.Buffer
	announceNetworkAttach(&buf, "bubble-foo_default")
	require.Equal(t, "→ attached to network bubble-foo_default\n", buf.String())

	buf.Reset()
	announceNetworkAttach(&buf, "")
	require.Equal(t, 0, buf.Len(), "an isolated (empty-name) run announces nothing")
}

func TestProbeNetworkReachable_LoopbackDownReturnsChecklist(t *testing.T) {
	routeShellOutputToShellExec(t)
	origShell := runShellExec
	t.Cleanup(func() { runShellExec = origShell })

	var probeArgs []string
	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "--runtime runsc --network") {
			probeArgs = args
			return []byte("LOOPBACK_DOWN\n"), fakeExitError(1)
		}
		t.Fatalf("unexpected runShellExec args: %v", args)
		return nil, nil
	}

	cfg := config.Config{MainRepo: "proj", Name: "bubble-foo-0000000000000000", ContainerdUser: "wanderer"}
	err := probeNetworkReachable("bubble-foo-0000000000000000", cfg, "bubble-foo_default")
	require.Error(t, err)

	msg := err.Error()
	require.Contains(t, msg, "bubble-foo_default", "the checklist must name the offending network")
	require.Contains(t, msg, "loopback", "the checklist must name the loopback cause")
	require.Contains(t, msg, "nc -z", "the checklist must steer to TCP-by-name reachability")
	require.NotContains(t, msg, "ping", "reachability guidance must not mention ICMP ping")
	require.NotContains(t, msg, "nslookup", "reachability guidance must not mention DNS nslookup")

	idx := indexOf(probeArgs, "--network")
	require.NotEqual(t, -1, idx, "the probe must pass the network as a --network argv flag")
	require.Equal(t, "bubble-foo_default", probeArgs[idx+1], "the network name must immediately follow --network")
	scriptIdx := indexOf(probeArgs, "-lc")
	require.NotEqual(t, -1, scriptIdx)
	require.NotContains(t, probeArgs[scriptIdx+1], "bubble-foo_default", "the probe script must not interpolate the network name (argv-only)")
}

func TestProbeNetworkReachable_HealthyEmptyNetworkPassesSilently(t *testing.T) {
	routeShellOutputToShellExec(t)
	origShell := runShellExec
	t.Cleanup(func() { runShellExec = origShell })

	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "--runtime runsc --network") {
			return []byte(""), nil
		}
		t.Fatalf("unexpected runShellExec args: %v", args)
		return nil, nil
	}

	cfg := config.Config{MainRepo: "proj", Name: "bubble-foo-0000000000000000", ContainerdUser: "wanderer"}
	err := probeNetworkReachable("bubble-foo-0000000000000000", cfg, "bubble-foo_default")
	require.NoError(t, err, "a healthy loopback-up network with no peers is benign")
}

func TestProbeNetworkReachable_UnrecognizedFailureWraps(t *testing.T) {
	routeShellOutputToShellExec(t)
	origShell := runShellExec
	t.Cleanup(func() { runShellExec = origShell })

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("some unrelated nerdctl failure"), fakeExitError(1)
	}

	cfg := config.Config{MainRepo: "proj", Name: "bubble-foo-0000000000000000", ContainerdUser: "wanderer"}
	err := probeNetworkReachable("bubble-foo-0000000000000000", cfg, "bubble-foo_default")
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to probe sandbox network reachability")
	require.Contains(t, err.Error(), "some unrelated nerdctl failure")
}

func TestEnterShell_ProbeFailureAbortsBeforeAttach(t *testing.T) {
	routeShellOutputToShellExec(t)
	origShell := runContainerShell
	origExec := runShellExec
	origBuild := runBuildImage
	origProbe := probeNetworkReachable
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		runBuildImage = origBuild
		probeNetworkReachable = origProbe
	})

	cfg := syncWorkspaceTestConfig(t)
	runBuildImage = func(name string, cfg config.Config) error {
		t.Fatal("runBuildImage must not be called when image inspect succeeds")
		return nil
	}

	runShellExec = func(name string, args ...string) ([]byte, error) {
		if len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME" {
			return []byte("/home/testuser\n"), nil
		}
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "network inspect"):
			return []byte("[{}]"), nil
		case strings.Contains(joined, "sudo cat"):
			return []byte(patchedConflist), nil
		case strings.Contains(joined, "sudo cp"):
			return nil, nil
		default:
			return []byte("ok"), nil
		}
	}

	probeNetworkReachable = func(vmName string, cfg config.Config, networkName string) error {
		return networkProbeChecklistError(networkName, []string{"LOOPBACK_DOWN"})
	}

	runContainerShell = func(vmName string, cfg config.Config, networkName string, stdin io.Reader, stdout, stderr io.Writer) error {
		t.Fatal("runContainerShell must not be called when the network probe fails")
		return nil
	}

	stubWorkspaceSyncPush(t)

	err := EnterShell("bubble-testshell-0000000000000000", cfg, t.TempDir(), "")
	require.Error(t, err)
	require.Contains(t, err.Error(), "loopback", "the aborting error must be the loopback checklist")
}

func TestEnterShell_ProbeRunsOnNetworkedPath(t *testing.T) {
	routeShellOutputToShellExec(t)
	origShell := runContainerShell
	origExec := runShellExec
	origBuild := runBuildImage
	origProbe := probeNetworkReachable
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		runBuildImage = origBuild
		probeNetworkReachable = origProbe
	})

	cfg := syncWorkspaceTestConfig(t)
	runBuildImage = func(name string, cfg config.Config) error { return nil }

	runShellExec = func(name string, args ...string) ([]byte, error) {
		if len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME" {
			return []byte("/home/testuser\n"), nil
		}
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "network inspect"):
			return []byte("[{}]"), nil
		case strings.Contains(joined, "sudo cat"):
			return []byte(patchedConflist), nil
		case strings.Contains(joined, "sudo cp"):
			return nil, nil
		default:
			return []byte("ok"), nil
		}
	}

	var probedNet, attachedNet string
	probeNetworkReachable = func(vmName string, cfg config.Config, networkName string) error {
		probedNet = networkName
		return nil
	}
	runContainerShell = func(vmName string, cfg config.Config, networkName string, stdin io.Reader, stdout, stderr io.Writer) error {
		attachedNet = networkName
		return nil
	}

	stubWorkspaceSyncPush(t)

	err := EnterShell("bubble-testshell-0000000000000000", cfg, t.TempDir(), "")
	require.NoError(t, err)
	require.Equal(t, network.ComposeNetwork(cfg.Name), probedNet, "the probe must run against the resolved network before attach")
	require.Equal(t, network.ComposeNetwork(cfg.Name), attachedNet)
}

func TestBuildContainerRunArgs_WorkspaceMountNotReadOnly(t *testing.T) {
	cfg := buildContainerRunArgsTestConfig(t, "bubble-x", "wanderer")
	args := mustRunArgs(t, "bubble-x", "/home/vmuser/workspace", cfg, nil, "")

	require.Contains(t, args, "/home/vmuser/workspace:/home/wanderer/bubble/proj")
	require.NotContains(t, args, "/home/vmuser/workspace:/home/wanderer/bubble:ro")
}

func TestBuildContainerRunArgs_PureAndDeterministic(t *testing.T) {
	cfg := buildContainerRunArgsTestConfig(t, "bubble-x", "wanderer")
	first := mustRunArgs(t, "bubble-x", "/home/vmuser/workspace", cfg, []string{"TERM=xterm-256color"}, "")
	second := mustRunArgs(t, "bubble-x", "/home/vmuser/workspace", cfg, []string{"TERM=xterm-256color"}, "")

	require.Equal(t, first, second)
}

func TestBuildContainerRunArgs_CredentialMountsAreReadWrite(t *testing.T) {
	cfg := buildContainerRunArgsTestConfig(t, "bubble-x", "wanderer")
	args := mustRunArgs(t, "bubble-x", "/home/vmuser/workspace", cfg, nil, "")

	require.Contains(t, args, "/home/wanderer/.claude:/home/wanderer/.claude")
	require.Contains(t, args, "/home/wanderer/.cursor:/home/wanderer/.cursor")
	require.Contains(t, args, "/home/wanderer/.config/cursor:/home/wanderer/.config/cursor")
	require.Contains(t, args, "/home/wanderer/.claude.json:/home/wanderer/.claude.json")
	for _, a := range args {
		require.False(t, strings.HasSuffix(a, ":ro"), "no argv element should carry a :ro suffix, got %q", a)
	}
}

func TestBuildContainerRunArgs_NoTerminalEnv_OmitsEFlags(t *testing.T) {
	cfg := buildContainerRunArgsTestConfig(t, "bubble-x", "wanderer")
	args := mustRunArgs(t, "bubble-x", "/home/vmuser/workspace", cfg, nil, "")

	for i, a := range args {
		if a == "-e" {
			require.Equal(t, "BUBBLE_DIR=/home/wanderer/bubble/proj", args[i+1], "without terminal env, BUBBLE_DIR is the only variable passed")
		}
	}
}

func TestBuildContainerRunArgs_PassesThroughTerminalEnv(t *testing.T) {
	cfg := buildContainerRunArgsTestConfig(t, "bubble-x", "wanderer")
	args := mustRunArgs(t, "bubble-x", "/home/vmuser/workspace", cfg,
		[]string{"TERM=xterm-256color", "TERM_PROGRAM=iTerm.app"}, "")

	require.Equal(t, []string{
		"shell", "bubble-x", "--",
		"sudo", "nerdctl", "run", "--rm", "-it", "--detach-keys", unusedDetachKeys, "--name", "bubble-x-shell-abc",
		"--runtime", "runsc",
		"--security-opt=no-new-privileges",
		"--user", "wanderer",
		"-e", "TERM=xterm-256color",
		"-e", "TERM_PROGRAM=iTerm.app",
		"-v", "/home/wanderer/.cursor:/home/wanderer/.cursor",
		"-v", "/home/wanderer/.config/cursor:/home/wanderer/.config/cursor",
		"-v", "/home/wanderer/.claude:/home/wanderer/.claude",
		"-v", "/home/wanderer/.claude.json:/home/wanderer/.claude.json",
		"-e", "BUBBLE_DIR=/home/wanderer/bubble/proj",
		"-v", "/home/vmuser/workspace:/home/wanderer/bubble/proj",
		"-w", "/home/wanderer/bubble/proj",
		"--label", "bubble.session=bubble-x",
		"bubble-agent",
		"bash", "-l",
	}, args)
}

func unsetAllHostTerminalEnvVars(t *testing.T) {
	t.Helper()
	for _, key := range hostTerminalEnvVars {
		original, wasSet := os.LookupEnv(key)
		require.NoError(t, os.Unsetenv(key))
		t.Cleanup(func() {
			if wasSet {
				_ = os.Setenv(key, original)
			}
		})
	}
}

func TestHostTerminalEnv_OnlyIncludesSetVars(t *testing.T) {
	unsetAllHostTerminalEnvVars(t)
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("TERM_PROGRAM", "iTerm.app")

	pairs := hostTerminalEnv()

	require.Equal(t, []string{"TERM=xterm-256color", "TERM_PROGRAM=iTerm.app"}, pairs)
}

func TestHostTerminalEnv_NoneSetReturnsEmpty(t *testing.T) {
	unsetAllHostTerminalEnvVars(t)

	pairs := hostTerminalEnv()

	require.Empty(t, pairs)
}

func TestBuildContainerRunArgs_UserAndMountsUseRunUserParam(t *testing.T) {
	wandererCfg := buildContainerRunArgsTestConfig(t, "bubble-x", "wanderer")
	otherCfg := buildContainerRunArgsTestConfig(t, "bubble-x", "other")
	wanderer := mustRunArgs(t, "bubble-x", "/home/vmuser/workspace", wandererCfg, nil, "")
	other := mustRunArgs(t, "bubble-x", "/home/vmuser/workspace", otherCfg, nil, "")

	require.Contains(t, wanderer, "wanderer")
	require.NotContains(t, wanderer, "other")
	require.Contains(t, other, "other")
	require.NotContains(t, other, "wanderer")

	require.Contains(t, wanderer, "/home/wanderer/.claude:/home/wanderer/.claude")
	require.Contains(t, other, "/home/other/.claude:/home/other/.claude")

	require.Contains(t, wanderer, "/home/vmuser/workspace:/home/wanderer/bubble/proj")
	require.Contains(t, other, "/home/vmuser/workspace:/home/other/bubble/proj")

	require.Contains(t, wanderer, "/home/wanderer/bubble/proj")
	require.Contains(t, other, "/home/other/bubble/proj")
}

func TestRunWithTerminalRestoreOnPanic_RestoresBeforeRepanicking(t *testing.T) {
	origRestore := termRestore
	t.Cleanup(func() { termRestore = origRestore })

	var restoreCalled bool
	var capturedFd int
	termRestore = func(fd int, oldState *term.State) error {
		restoreCalled = true
		capturedFd = fd
		return nil
	}

	require.Panics(t, func() {
		runWithTerminalRestoreOnPanic(42, nil, func() { panic("boom") })
	})

	require.True(t, restoreCalled, "termRestore must be called before the panic propagates")
	require.Equal(t, 42, capturedFd)
}

func TestRunWithTerminalRestoreOnPanic_NoPanicDoesNotCallRestore(t *testing.T) {
	origRestore := termRestore
	t.Cleanup(func() { termRestore = origRestore })

	var restoreCalled bool
	termRestore = func(fd int, oldState *term.State) error {
		restoreCalled = true
		return nil
	}

	require.NotPanics(t, func() {
		runWithTerminalRestoreOnPanic(42, nil, func() {})
	})

	require.False(t, restoreCalled, "termRestore must not be called when fn does not panic")
}

func TestRunContainerShell_MakeRawFailureStartsNothing(t *testing.T) {
	routeShellOutputToShellExec(t)
	origExec := runShellExec
	origExecCommand := execCommand
	origMakeRaw := termMakeRaw
	origRestore := termRestore
	t.Cleanup(func() {
		runShellExec = origExec
		execCommand = origExecCommand
		termMakeRaw = origMakeRaw
		termRestore = origRestore
	})

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("/home/testuser\n"), nil
	}

	var capturedCmd *exec.Cmd
	execCommand = func(name string, arg ...string) *exec.Cmd {
		capturedCmd = exec.Command("sleep", "5")
		return capturedCmd
	}

	termMakeRaw = func(fd int) (*term.State, error) {
		return nil, errors.New("not a tty (test)")
	}
	termRestore = func(fd int, oldState *term.State) error { return nil }

	t.Setenv("HOME", t.TempDir())

	cfg := config.Config{MainRepo: "proj", Name: "bubble-testshell-0000000000000000", ContainerdUser: "wanderer"}
	err := runContainerShell("bubble-testshell-0000000000000000", cfg, "", strings.NewReader(""), io.Discard, io.Discard)
	require.Error(t, err)
	require.Contains(t, err.Error(), "not a tty (test)")

	require.NotNil(t, capturedCmd)
	require.Nil(t, capturedCmd.Process, "without a terminal the session must not start, or its container would be left in the VM")
}

func TestEnterShell_SuccessPassesThroughStdIO(t *testing.T) {
	routeShellOutputToShellExec(t)
	origShell := runContainerShell
	origExec := runShellExec
	origBuild := runBuildImage
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		runBuildImage = origBuild
	})

	runShellExec = func(name string, args ...string) ([]byte, error) {
		if len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME" {
			return []byte("/home/testuser\n"), nil
		}
		if len(args) >= 4 && args[2] == "network" && args[3] == "inspect" {
			return []byte("no such object"), fakeExitError(1)
		}
		return []byte("ok"), nil
	}
	cfg := syncWorkspaceTestConfig(t)
	runBuildImage = func(name string, cfg config.Config) error {
		t.Fatal("runBuildImage must not be called when image inspect succeeds")
		return nil
	}

	called := false
	runContainerShell = func(vmName string, cfg config.Config, networkName string, stdin io.Reader, stdout, stderr io.Writer) error {
		called = true
		require.Equal(t, "bubble-testshell-0000000000000000", vmName)
		require.Equal(t, os.Stdin, stdin)
		require.Equal(t, os.Stdout, stdout)
		require.Equal(t, os.Stderr, stderr)
		return nil
	}

	stubWorkspaceSyncPush(t)

	err := EnterShell("bubble-testshell-0000000000000000", cfg, "/tmp/bubble-test-project", "")
	require.NoError(t, err)
	require.True(t, called)
}

func TestEnterShell_PropagatesContainerExitCodeSilently(t *testing.T) {
	routeShellOutputToShellExec(t)
	origShell := runContainerShell
	origExec := runShellExec
	origBuild := runBuildImage
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		runBuildImage = origBuild
	})

	runShellExec = func(name string, args ...string) ([]byte, error) {
		if len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME" {
			return []byte("/home/testuser\n"), nil
		}
		if len(args) >= 4 && args[2] == "network" && args[3] == "inspect" {
			return []byte("no such object"), fakeExitError(1)
		}
		return []byte("ok"), nil
	}
	cfg := syncWorkspaceTestConfig(t)
	runBuildImage = func(name string, cfg config.Config) error {
		t.Fatal("runBuildImage must not be called when image inspect succeeds")
		return nil
	}

	runContainerShell = func(vmName string, cfg config.Config, networkName string, stdin io.Reader, stdout, stderr io.Writer) error {
		return fakeExitError(7)
	}

	stubWorkspaceSyncPush(t)

	err := EnterShell("bubble-testshell-0000000000000000", cfg, "/tmp/bubble-test-project", "")
	require.Error(t, err)

	var silentErr *subprocess.SilentExitError
	require.True(t, errors.As(err, &silentErr), "expected a *subprocess.SilentExitError")
	require.Equal(t, 7, silentErr.Code)
	require.NotContains(t, err.Error(), "Failed to enter container shell")
}

func TestEnterShell_WrapsNonExitError(t *testing.T) {
	routeShellOutputToShellExec(t)
	origShell := runContainerShell
	origExec := runShellExec
	origBuild := runBuildImage
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		runBuildImage = origBuild
	})

	runShellExec = func(name string, args ...string) ([]byte, error) {
		if len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME" {
			return []byte("/home/testuser\n"), nil
		}
		if len(args) >= 4 && args[2] == "network" && args[3] == "inspect" {
			return []byte("no such object"), fakeExitError(1)
		}
		return []byte("ok"), nil
	}
	cfg := syncWorkspaceTestConfig(t)
	runBuildImage = func(name string, cfg config.Config) error {
		t.Fatal("runBuildImage must not be called when image inspect succeeds")
		return nil
	}

	runContainerShell = func(vmName string, cfg config.Config, networkName string, stdin io.Reader, stdout, stderr io.Writer) error {
		return errors.New("exec boom")
	}

	stubWorkspaceSyncPush(t)

	err := EnterShell("bubble-testshell-0000000000000000", cfg, "/tmp/bubble-test-project", "")
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to enter container shell")
	require.Contains(t, err.Error(), "exec boom")
}

func TestEnterShell_AlreadyPrefixedErrorPassesThroughUnmodified(t *testing.T) {
	routeShellOutputToShellExec(t)
	origShell := runContainerShell
	origExec := runShellExec
	origBuild := runBuildImage
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		runBuildImage = origBuild
	})

	runShellExec = func(name string, args ...string) ([]byte, error) {
		if len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME" {
			return []byte("/home/testuser\n"), nil
		}
		if len(args) >= 4 && args[2] == "network" && args[3] == "inspect" {
			return []byte("no such object"), fakeExitError(1)
		}
		return []byte("ok"), nil
	}
	cfg := syncWorkspaceTestConfig(t)
	runBuildImage = func(name string, cfg config.Config) error {
		t.Fatal("runBuildImage must not be called when image inspect succeeds")
		return nil
	}

	innerErr := subprocess.WrapExitError("Failed to resolve sandbox home directory", []byte("boom"), fakeExitError(1))
	runContainerShell = func(vmName string, cfg config.Config, networkName string, stdin io.Reader, stdout, stderr io.Writer) error {
		return innerErr
	}

	stubWorkspaceSyncPush(t)

	err := EnterShell("bubble-testshell-0000000000000000", cfg, "/tmp/bubble-test-project", "")
	require.Error(t, err)
	require.Equal(t, innerErr.Error(), err.Error(), "an already-prefixed error must pass through unmodified, not be wrapped a second time")
	require.Equal(t, 1, strings.Count(err.Error(), "bubble: error:"), "the error message must contain exactly one bubble: error: prefix")
}

func TestEnterShell_RebuildsMissingImageAndEnters(t *testing.T) {
	routeShellOutputToShellExec(t)
	origShell := runContainerShell
	origExec := runShellExec
	origBuild := runBuildImage
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		runBuildImage = origBuild
	})

	runShellExec = func(name string, args ...string) ([]byte, error) {
		if len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME" {
			return []byte("/home/testuser\n"), nil
		}
		if len(args) >= 5 && args[0] == "sudo" && args[1] == "nerdctl" && args[2] == "image" && args[3] == "inspect" && args[4] == "bubble-agent" {
			return []byte("Error: no such object: bubble-agent"), fakeExitError(1)
		}
		if len(args) >= 4 && args[2] == "network" && args[3] == "inspect" {
			return []byte("no such object"), fakeExitError(1)
		}
		return []byte("ok"), nil
	}

	sandboxDir := t.TempDir()
	testCfg := config.Config{MainRepo: "proj", Name: "bubble-testshell-0000000000000000", SandboxDir: sandboxDir, ContainerdUser: "wanderer"}
	require.NoError(t, os.WriteFile(testCfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))

	var builtName string
	var builtCfg config.Config
	runBuildImage = func(name string, cfg config.Config) error {
		builtName = name
		builtCfg = cfg
		return nil
	}

	called := false
	runContainerShell = func(vmName string, cfg config.Config, networkName string, stdin io.Reader, stdout, stderr io.Writer) error {
		called = true
		return nil
	}

	stubWorkspaceSyncPush(t)

	err := EnterShell("bubble-testshell-0000000000000000", testCfg, "/tmp/bubble-test-project", "")
	require.NoError(t, err)
	require.True(t, called)
	require.Equal(t, "bubble-testshell-0000000000000000", builtName)
	require.Equal(t, "bubble-testshell-0000000000000000", builtCfg.Name)
}

func TestEnterShell_InspectFailureNonMissingIsReturned(t *testing.T) {
	routeShellOutputToShellExec(t)
	origShell := runContainerShell
	origExec := runShellExec
	origBuild := runBuildImage
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		runBuildImage = origBuild
	})

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("permission denied"), fakeExitError(1)
	}
	runBuildImage = func(name string, cfg config.Config) error {
		t.Fatal("runBuildImage must not be called for non-missing inspect errors")
		return nil
	}
	runContainerShell = func(vmName string, cfg config.Config, networkName string, stdin io.Reader, stdout, stderr io.Writer) error {
		t.Fatal("runContainerShell must not be called when inspect fails")
		return nil
	}

	cfg := config.Config{MainRepo: "proj", Name: "bubble-testshell-0000000000000000", ContainerdUser: "wanderer"}
	err := EnterShell("bubble-testshell-0000000000000000", cfg, "/tmp/bubble-test-project", "")
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to check bubble-agent image")
	require.Contains(t, err.Error(), "permission denied", "the real subprocess diagnostic text must survive into the wrapped error, not just the context string")
}

func TestReadBubbleignore_MissingFileReturnsNilNil(t *testing.T) {
	dir := t.TempDir()

	lines, err := readBubbleIgnore(dir)
	require.NoError(t, err)
	require.Equal(t, IgnoreMatcher{}, lines)
}

func TestReadBubbleignore_ParsesCommentsAndBlankLines(t *testing.T) {
	dir := t.TempDir()
	content := "foo/\n\n# a comment\n  bar.log  \n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".bubbleignore"), []byte(content), 0o644))

	lines, err := readBubbleIgnore(dir)
	require.NoError(t, err)
	require.Equal(t, IgnoreMatcher{excludes: []string{"foo/", "bar.log"}, rules: []string{"foo/", "bar.log"}}, lines)
}

func TestBuildRsyncArgs_DefaultAndExtraExcludes(t *testing.T) {
	args := buildRsyncArgs(IgnoreMatcher{excludes: []string{"a/", "b/"}}, "/src/", "/dst/")
	require.Equal(t, []string{"rsync", "-a", "--delete", "--delete-excluded", "--exclude", "a/", "--exclude", "b/", "/src/", "/dst/"}, args)
}

func TestBuildRsyncArgs_DuplicatePatternPreservedUnchanged(t *testing.T) {
	args := buildRsyncArgs(IgnoreMatcher{excludes: []string{"node_modules/", "node_modules/"}}, "/src/", "/dst/")
	require.Equal(t, []string{"rsync", "-a", "--delete", "--delete-excluded", "--exclude", "node_modules/", "--exclude", "node_modules/", "/src/", "/dst/"}, args)
}

func TestEnterShell_AllowsSecondSameDirSession(t *testing.T) {
	routeShellOutputToShellExec(t)
	origShell := runContainerShell
	origBuild := runBuildImage
	origList := listLiveSessions
	origPush := runRsyncPush
	origProbe := probeWorkspaceState
	origSentinel := workspaceSyncSentinelPresent
	t.Cleanup(func() {
		runContainerShell = origShell
		runBuildImage = origBuild
		listLiveSessions = origList
		runRsyncPush = origPush
		probeWorkspaceState = origProbe
		workspaceSyncSentinelPresent = origSentinel
	})

	cfg := syncWorkspaceTestConfig(t)
	runBuildImage = func(name string, cfg config.Config) error { return nil }
	origExec := runShellExec
	t.Cleanup(func() { runShellExec = origExec })
	runShellExec = func(name string, args ...string) ([]byte, error) {
		if len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME" {
			return []byte("/home/testuser\n"), nil
		}
		if len(args) >= 4 && args[2] == "network" && args[3] == "inspect" {
			return []byte("no such object"), fakeExitError(1)
		}
		return []byte("ok"), nil
	}

	listLiveSessions = func(vmName string) ([]string, error) {
		return []string{cfg.Name}, nil
	}

	probeWorkspaceState = func(vmName string, cfg config.Config, workspaceDest string) (workspaceState, error) {
		return workspacePopulated, nil
	}
	workspaceSyncSentinelPresent = func(vmName string, cfg config.Config) (bool, error) { return true, nil }

	runRsyncPush = func(args ...string) ([]byte, error) {
		t.Fatal("entering an already-populated workspace must not push over it, concurrent session or not")
		return nil, nil
	}
	reached := false
	runContainerShell = func(vmName string, cfg config.Config, networkName string, stdin io.Reader, stdout, stderr io.Writer) error {
		reached = true
		return nil
	}

	err := EnterShell(cfg.Name, cfg, t.TempDir(), "")
	require.NoError(t, err, "a second shell into a sandbox that already has a live session must succeed")
	require.True(t, reached, "the second session must reach the container shell")
}

func syncWorkspaceTestConfig(t *testing.T) config.Config {
	t.Helper()
	sandboxDir := t.TempDir()
	cfg := config.Config{
		MainRepo:       "proj",
		Name:           "bubble-testshell-0000000000000000",
		SandboxDir:     sandboxDir,
		ContainerdUser: "wanderer",
	}
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))
	return cfg
}

func stubWorkspaceSyncPush(t *testing.T) {
	t.Helper()
	stageFakeLimaSSHConfig(t, "bubble-testshell-0000000000000000")
	orig := runRsyncPush
	origProbe := probeWorkspaceState
	origSentinel := workspaceSyncSentinelPresent
	t.Cleanup(func() {
		runRsyncPush = orig
		probeWorkspaceState = origProbe
		workspaceSyncSentinelPresent = origSentinel
	})
	runRsyncPush = func(args ...string) ([]byte, error) { return []byte(""), nil }
	probeWorkspaceState = func(vmName string, cfg config.Config, workspaceDest string) (workspaceState, error) {
		return workspacePopulated, nil
	}
	workspaceSyncSentinelPresent = func(vmName string, cfg config.Config) (bool, error) { return true, nil }
}

func TestEnterShell_ResumeDoesNotResync(t *testing.T) {
	routeShellOutputToShellExec(t)
	origShell := runContainerShell
	origExec := runShellExec
	origPush := runRsyncPush
	origBuild := runBuildImage
	origProbe := probeWorkspaceState
	origSentinel := workspaceSyncSentinelPresent
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		runRsyncPush = origPush
		runBuildImage = origBuild
		probeWorkspaceState = origProbe
		workspaceSyncSentinelPresent = origSentinel
	})

	stageFakeLimaSSHConfig(t, "bubble-testshell-0000000000000000")

	cfg := syncWorkspaceTestConfig(t)

	runBuildImage = func(name string, cfg config.Config) error {
		t.Fatal("runBuildImage must not be called when image inspect succeeds")
		return nil
	}

	var probedDest string
	probeWorkspaceState = func(vmName string, cfg config.Config, workspaceDest string) (workspaceState, error) {
		probedDest = workspaceDest
		return workspacePopulated, nil
	}
	workspaceSyncSentinelPresent = func(vmName string, cfg config.Config) (bool, error) { return true, nil }

	runRsyncPush = func(args ...string) ([]byte, error) {
		t.Fatal("re-entering a populated, sync-confirmed workspace must not push over it")
		return nil, nil
	}

	var chownArgs []string
	runShellExec = func(name string, args ...string) ([]byte, error) {
		switch {
		case len(args) >= 4 && args[2] == "network" && args[3] == "inspect":
			return []byte("no such object"), fakeExitError(1)
		case len(args) >= 3 && args[0] == "sudo" && args[1] == "nerdctl" && args[2] == "image":
			return []byte("ok"), nil
		case len(args) >= 3 && args[0] == "sudo" && args[1] == "nerdctl" && args[2] == "ps":
			return []byte(""), nil
		case len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME":
			return []byte("/home/testuser\n"), nil
		case len(args) >= 2 && args[0] == "sudo" && args[1] == "chown":
			chownArgs = args
			return []byte(""), nil
		}
		t.Fatalf("unexpected runShellExec args: %v", args)
		return nil, nil
	}

	entered := false
	runContainerShell = func(vmName string, cfg config.Config, networkName string, stdin io.Reader, stdout, stderr io.Writer) error {
		entered = true
		return nil
	}

	err := EnterShell("bubble-testshell-0000000000000000", cfg, t.TempDir(), "")
	require.NoError(t, err)
	require.True(t, entered, "the container shell must still start on the resume path")
	require.Equal(t, "/home/testuser/workspace", probedDest, "the probe must target the project-scoped workspace path")
	require.Equal(t, []string{"sudo", "chown", "-Rh", "--from=0", "1001:1001", "/home/testuser/workspace"}, chownArgs,
		"ownership normalization must still run when the workspace is reused")
}

func TestSyncWorkspace_CallOrderAndArgs(t *testing.T) {
	routeShellOutputToShellExec(t)
	origExec := runShellExec
	origPush := runRsyncPush
	t.Cleanup(func() {
		runShellExec = origExec
		runRsyncPush = origPush
	})

	stageFakeLimaSSHConfig(t, "bubble-testshell-0000000000000000")

	projectDir := t.TempDir()

	cfg := syncWorkspaceTestConfig(t)

	var calls [][]string
	runShellExec = func(name string, args ...string) ([]byte, error) {
		calls = append(calls, args)
		switch {
		case len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME":
			return []byte("/home/testuser\n"), nil
		case len(args) >= 1 && args[0] == "mkdir":
			return []byte(""), nil
		case len(args) >= 2 && args[0] == "sudo" && args[1] == "chown":
			return []byte(""), nil
		}
		t.Fatalf("unexpected runShellExec args: %v", args)
		return nil, nil
	}

	var pushArgs []string
	pushCalled := false
	runRsyncPush = func(args ...string) ([]byte, error) {
		pushCalled = true
		pushArgs = args
		return []byte(""), nil
	}

	err := syncWorkspace(lockFor(cfg), "bubble-testshell-0000000000000000", cfg, projectDir)
	require.NoError(t, err)

	require.Len(t, calls, 3)
	require.Equal(t, []string{"sh", "-c", "echo $HOME"}, calls[0])
	require.Equal(t, []string{"mkdir", "-p", "/home/testuser/workspace"}, calls[1])
	require.Equal(t, []string{"sudo", "chown", "-Rh", "1001:1001", "/home/testuser/workspace"}, calls[2])

	require.True(t, pushCalled, "per-project sync must push over host rsync so owner-only files are read as the host user, not guest-root over the mount")
	require.Equal(t, projectDir+"/", pushArgs[len(pushArgs)-2])
	require.Equal(t, "lima-bubble-testshell-0000000000000000:/home/testuser/workspace/", pushArgs[len(pushArgs)-1])
	require.Contains(t, pushArgs, "--delete")
	require.Contains(t, pushArgs, "--delete-excluded")
	require.Contains(t, pushArgs, "--rsync-path=sudo rsync")
	require.NotContains(t, pushArgs, "rsync", "argv[0] rsync must be stripped; host rsync is exec'd directly")
	eIdx := indexOf(pushArgs, "-e")
	require.NotEqual(t, -1, eIdx, "transport flag -e must be present")
	require.True(t, strings.HasPrefix(pushArgs[eIdx+1], "ssh -F "), "transport must be ssh -F <staged path>")
}

func TestSyncWorkspace_RsyncFailureWrapsError(t *testing.T) {
	routeShellOutputToShellExec(t)
	origExec := runShellExec
	origPush := runRsyncPush
	t.Cleanup(func() {
		runShellExec = origExec
		runRsyncPush = origPush
	})

	stageFakeLimaSSHConfig(t, "bubble-testshell-0000000000000000")

	projectDir := t.TempDir()

	cfg := config.Config{MainRepo: "proj", Name: "bubble-testshell-0000000000000000", ContainerdUser: "wanderer", SandboxDir: t.TempDir()}
	runShellExec = func(name string, args ...string) ([]byte, error) {
		switch {
		case len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME":
			return []byte("/home/testuser\n"), nil
		case len(args) >= 1 && args[0] == "mkdir":
			return []byte(""), nil
		}
		t.Fatalf("unexpected runShellExec args: %v", args)
		return nil, nil
	}
	runRsyncPush = func(args ...string) ([]byte, error) {
		return []byte("rsync failed"), fakeExitError(23)
	}

	err := syncWorkspace(lockFor(cfg), "bubble-testshell-0000000000000000", cfg, projectDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to sync project into sandbox")
	require.Contains(t, err.Error(), "rsync failed", "the real subprocess diagnostic text must survive into the wrapped error, not just the context string")
}

func TestEnterShell_FirstRunCallOrderIsImageProbeSyncShell(t *testing.T) {
	routeShellOutputToShellExec(t)
	origShell := runContainerShell
	origExec := runShellExec
	origPush := runRsyncPush
	origProbe := probeWorkspaceState
	origSentinelRead := workspaceSyncSentinelPresent
	origSentinelWrite := writeWorkspaceSyncSentinel
	stubClearSentinel(t)
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		runRsyncPush = origPush
		probeWorkspaceState = origProbe
		workspaceSyncSentinelPresent = origSentinelRead
		writeWorkspaceSyncSentinel = origSentinelWrite
	})

	stageFakeLimaSSHConfig(t, "bubble-testshell-0000000000000000")

	cfg := syncWorkspaceTestConfig(t)

	var order []string
	probeWorkspaceState = func(vmName string, cfg config.Config, workspaceDest string) (workspaceState, error) {
		order = append(order, "probe")
		return workspaceAbsent, nil
	}
	workspaceSyncSentinelPresent = func(vmName string, cfg config.Config) (bool, error) {
		t.Fatal("an absent workspace must be populated without consulting the sync marker")
		return false, nil
	}
	writeWorkspaceSyncSentinel = func(vmName string, cfg config.Config) error {
		order = append(order, "sentinel")
		return nil
	}

	runShellExec = func(name string, args ...string) ([]byte, error) {
		switch {
		case len(args) >= 4 && args[2] == "network" && args[3] == "inspect":
			return []byte("no such object"), fakeExitError(1)
		case len(args) >= 3 && args[0] == "sudo" && args[1] == "nerdctl" && args[2] == "ps":
			return []byte(""), nil
		case len(args) >= 3 && args[0] == "sudo" && args[1] == "nerdctl" && args[2] == "image":
			order = append(order, "image")
			return []byte("ok"), nil
		case len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME":
			order = append(order, "home")
			return []byte("/home/testuser\n"), nil
		case len(args) >= 1 && args[0] == "mkdir":
			order = append(order, "sync")
			return []byte("ok"), nil
		case len(args) >= 2 && args[0] == "sudo" && args[1] == "chown":
			order = append(order, "sync")
			return []byte("ok"), nil
		}
		t.Fatalf("unexpected runShellExec args: %v", args)
		return nil, nil
	}
	pushCount := 0
	runRsyncPush = func(args ...string) ([]byte, error) {
		pushCount++
		order = append(order, "sync")
		return []byte("ok"), nil
	}

	runContainerShell = func(vmName string, cfg config.Config, networkName string, stdin io.Reader, stdout, stderr io.Writer) error {
		order = append(order, "shell")
		return nil
	}

	err := EnterShell("bubble-testshell-0000000000000000", cfg, t.TempDir(), "")
	require.NoError(t, err)

	require.Equal(t, []string{"image", "home", "probe", "probe", "home", "sync", "sync", "sync", "sentinel", "shell"}, order,
		"the second probe is the populate decision re-taken under the workspace lock; without it a process that waited out a concurrent populate would copy over the winner's result")
	require.Equal(t, 1, pushCount, "a first run must populate the workspace exactly once")
}

func stubWorkspaceProbeExec(t *testing.T, out []byte, err error) *[][]string {
	t.Helper()
	return stubWorkspaceProbeStreams(t, out, nil, err)
}

func stubWorkspaceProbeStreams(t *testing.T, stdout, stderr []byte, err error) *[][]string {
	t.Helper()
	origProbe := probeVM
	t.Cleanup(func() { probeVM = origProbe })

	var calls [][]string
	probeVM = func(name string, args ...string) ([]byte, error) {
		calls = append(calls, args)
		if err != nil {
			return append(append([]byte{}, stdout...), stderr...), err
		}
		return stdout, nil
	}
	return &calls
}

func probeToken(state string) []byte {
	return []byte(workspaceProbeTokenPrefix + " " + state + "\n")
}

func TestProbeWorkspaceState_RunsPrivileged(t *testing.T) {
	calls := stubWorkspaceProbeExec(t, probeToken("populated"), nil)

	cfg := syncWorkspaceTestConfig(t)
	state, err := probeWorkspaceState(cfg.Name, cfg, "/home/testuser/workspace")
	require.NoError(t, err)
	require.Equal(t, workspacePopulated, state)

	require.Len(t, *calls, 1)
	argv := (*calls)[0]
	require.GreaterOrEqual(t, len(argv), 4)
	require.Equal(t, "sudo", argv[0],
		"an unprivileged listing of a 0700 workspace reads as empty, and a false empty drives a deleting re-sync over live work")
	require.Equal(t, "sh", argv[1])
	require.Equal(t, "-c", argv[2])
	require.Contains(t, argv[3], "WS='/home/testuser/workspace'", "the probed path must be single-quoted into the script")
}

func TestProbeWorkspaceState_ThreeStatesAndNotADir(t *testing.T) {
	cases := []struct {
		token string
		want  workspaceState
	}{
		{"absent", workspaceAbsent},
		{"empty", workspaceEmpty},
		{"populated", workspacePopulated},
		{"notadir", workspaceNotADir},
	}

	for _, tc := range cases {
		t.Run(tc.token, func(t *testing.T) {
			stubWorkspaceProbeExec(t, probeToken(tc.token), nil)

			cfg := syncWorkspaceTestConfig(t)
			state, err := probeWorkspaceState(cfg.Name, cfg, "/home/testuser/workspace")
			require.NoError(t, err)
			require.Equal(t, tc.want, state)
		})
	}
}

func TestProbeWorkspaceState_IgnoresStderrNoise(t *testing.T) {
	noise := []string{
		"WARN[0000] `vmType: qemu` is discouraged\n",
		"sudo: unable to resolve host bubble\n",
		"Warning: Permanently added '[127.0.0.1]:60022' to the list of known hosts.\n",
	}

	for _, tc := range noise {
		t.Run(strings.Fields(tc)[0], func(t *testing.T) {
			stubWorkspaceProbeStreams(t, probeToken("populated"), []byte(tc), nil)

			cfg := syncWorkspaceTestConfig(t)
			state, err := probeWorkspaceState(cfg.Name, cfg, "/home/testuser/workspace")
			require.NoError(t, err,
				"a benign diagnostic on stderr must never make a healthy sandbox unusable — under the combined-output seam this same input errored")
			require.Equal(t, workspacePopulated, state)
		})
	}
}

func TestProbeWorkspaceState_ReadsLastNonEmptyStdoutLine(t *testing.T) {
	stubWorkspaceProbeExec(t, []byte("some unrelated chatter\n\n"+workspaceProbeTokenPrefix+" empty\n\n"), nil)

	cfg := syncWorkspaceTestConfig(t)
	state, err := probeWorkspaceState(cfg.Name, cfg, "/home/testuser/workspace")
	require.NoError(t, err)
	require.Equal(t, workspaceEmpty, state)
}

func TestProbeWorkspaceState_UnknownOutputErrors(t *testing.T) {
	cases := []struct {
		name   string
		stdout string
	}{
		{"sudo lecture", "sudo: a password is required\n"},
		{"unprefixed state word", "populated\n"},
		{"state word inside a longer token", workspaceProbeTokenPrefix + " unpopulated-yet\n"},
		{"state word inside a longer sentence", "the workspace is populated already\n"},
		{"empty output", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubWorkspaceProbeExec(t, []byte(tc.stdout), nil)

			cfg := syncWorkspaceTestConfig(t)
			state, err := probeWorkspaceState(cfg.Name, cfg, "/home/testuser/workspace")
			require.Error(t, err, "matching is exact — an answer bubble does not recognize is never resolved to a state")
			require.Contains(t, err.Error(), "unexpected sandbox workspace probe output")
			require.Empty(t, state,
				"a diagnostic must never be read as a workspace state — an empty reading triggers a deleting re-sync")
		})
	}
}

func TestProbeWorkspaceState_UnknownOutputNamesWhatItSaw(t *testing.T) {
	stubWorkspaceProbeExec(t, []byte("sudo: a password is required\n"), nil)

	cfg := syncWorkspaceTestConfig(t)
	_, err := probeWorkspaceState(cfg.Name, cfg, "/home/testuser/workspace")
	require.Error(t, err)
	require.Contains(t, err.Error(), "sudo: a password is required",
		"the unrecognized output must be named so the operator can see what leaked into the probe")
}

func TestProbeWorkspaceState_SubprocessFailureWraps(t *testing.T) {
	stubWorkspaceProbeStreams(t, nil, []byte("boom"), fakeExitError(1))

	cfg := syncWorkspaceTestConfig(t)
	_, err := probeWorkspaceState(cfg.Name, cfg, "/home/testuser/workspace")
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to inspect the sandbox workspace")
	require.Contains(t, err.Error(), "boom",
		"the real subprocess diagnostic text must survive into the wrapped error, not just the context string")
}

func TestProbeWorkspaceState_NotADir(t *testing.T) {
	stubWorkspaceProbeExec(t, probeToken("notadir"), nil)

	cfg := syncWorkspaceTestConfig(t)
	state, err := probeWorkspaceState(cfg.Name, cfg, "/home/testuser/workspace")
	require.NoError(t, err)
	require.Equal(t, workspaceNotADir, state,
		"a regular file, socket or dangling symlink at the workspace path is its own state, not absence")
}

func TestEnsureWorkspacePopulated_NotADirNamesThePathAndCopiesNothing(t *testing.T) {
	observed := stubWorkspacePopulateSeams(t, workspaceNotADir, false)
	routeShellOutputToShellExec(t)
	cfg := syncWorkspaceTestConfig(t)

	err := ensureWorkspacePopulated(cfg.Name, cfg, t.TempDir())
	require.Error(t, err)
	require.Contains(t, err.Error(), "/home/testuser/workspace",
		"the error must name the occupied path; the mkdir failure it replaces blamed the directory bubble was creating")
	require.Contains(t, err.Error(), "not a directory")
	require.Contains(t, err.Error(), "Remove it inside the sandbox")
	require.Equal(t, 0, observed.pushCount, "a workspace path bubble cannot use must never be copied into")
	require.Equal(t, 0, observed.sentinelPuts)
}

func stubWorkspaceReadoutSeams(t *testing.T, state workspaceState, marked bool, markErr error) *int {
	t.Helper()

	origExec := runShellExec
	origPush := runRsyncPush
	origProbe := probeWorkspaceState
	origRead := workspaceSyncSentinelPresent
	origWrite := writeWorkspaceSyncSentinel
	stubClearSentinel(t)
	t.Cleanup(func() {
		runShellExec = origExec
		runRsyncPush = origPush
		probeWorkspaceState = origProbe
		workspaceSyncSentinelPresent = origRead
		writeWorkspaceSyncSentinel = origWrite
	})
	routeShellOutputToShellExec(t)

	markerReads := 0
	probeWorkspaceState = func(string, config.Config, string) (workspaceState, error) {
		return state, nil
	}
	workspaceSyncSentinelPresent = func(string, config.Config) (bool, error) {
		markerReads++
		return marked, markErr
	}
	writeWorkspaceSyncSentinel = func(string, config.Config) error {
		t.Fatal("status is read-only: it must never write the workspace sync marker")
		return nil
	}
	runRsyncPush = func(args ...string) ([]byte, error) {
		t.Fatalf("status is read-only: it must never push the host tree into the workspace: %v", args)
		return nil, nil
	}
	runShellExec = func(name string, args ...string) ([]byte, error) {
		if len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME" {
			return []byte("/home/testuser\n"), nil
		}
		t.Fatalf("status is read-only: no mkdir, chown or touch may reach the VM: %v", args)
		return nil, nil
	}
	return &markerReads
}

func TestWorkspaceState_PopulatedWithMarkerIsDurable(t *testing.T) {
	stubWorkspaceReadoutSeams(t, workspacePopulated, true, nil)
	cfg := syncWorkspaceTestConfig(t)

	state, err := WorkspaceState(cfg.Name, cfg)
	require.NoError(t, err)
	require.Equal(t, workspaceReadoutPopulated, state)
}

func TestWorkspaceState_PopulatedWithoutMarkerReportsPendingReimport(t *testing.T) {
	stubWorkspaceReadoutSeams(t, workspacePopulated, false, nil)
	cfg := syncWorkspaceTestConfig(t)

	state, err := WorkspaceState(cfg.Name, cfg)
	require.NoError(t, err)
	require.Equal(t, workspaceReadoutPendingReimport, state,
		"this is the workspace the next entry re-imports from the host, and status is the command a user runs to decide whether entering is safe")
	require.NotEqual(t, workspaceReadoutPopulated, state)
	require.NotContains(t, state, "\n", "the readout is one tabwriter row")
	require.NotContains(t, state, "/", "the workspace row stays path-free")
}

func TestWorkspaceState_MarkerReadErrorStillReportsPopulated(t *testing.T) {
	stubWorkspaceReadoutSeams(t, workspacePopulated, false, errors.New("marker read unreachable"))
	cfg := syncWorkspaceTestConfig(t)

	state, err := WorkspaceState(cfg.Name, cfg)
	require.NoError(t, err,
		"WorkspaceState backs a read-only command that exits zero on every branch; a marker read failure must not become a command failure")
	require.Equal(t, workspaceReadoutPopulated, state)
}

func TestWorkspaceState_NonPopulatedNeverConsultsTheMarker(t *testing.T) {
	for _, state := range []workspaceState{workspaceAbsent, workspaceEmpty, workspaceNotADir} {
		t.Run(string(state), func(t *testing.T) {
			markerReads := stubWorkspaceReadoutSeams(t, state, true, nil)
			cfg := syncWorkspaceTestConfig(t)

			got, err := WorkspaceState(cfg.Name, cfg)
			require.NoError(t, err)
			require.Equal(t, string(state), got)
			require.Equal(t, 0, *markerReads,
				"the marker only qualifies the populated case; reading it otherwise is a call the readout cannot use")
		})
	}
}

type workspacePopulateProbe struct {
	pushCount        int
	sentinelPuts     int
	chownArgs        []string
	liveSessions     []string
	liveSessionCalls int
	notice           *bytes.Buffer
	noticeLenAtPush  int

	stackRows       []ContainerRow
	stackProbeCalls int

	liveExportProject string

	livenessProbeArgs [][]string
}

func stubWorkspacePopulateSeams(t *testing.T, state workspaceState, sentinelPresent bool) *workspacePopulateProbe {
	routeShellOutputToShellExec(t)
	t.Helper()

	origExec := runShellExec
	origPush := runRsyncPush
	origProbe := probeWorkspaceState
	origRead := workspaceSyncSentinelPresent
	origWrite := writeWorkspaceSyncSentinel
	stubClearSentinel(t)
	origSessions := listLiveSessions
	origContainers := listProjectContainers
	origNotice := workspaceNoticeWriter
	t.Cleanup(func() {
		runShellExec = origExec
		runRsyncPush = origPush
		probeWorkspaceState = origProbe
		workspaceSyncSentinelPresent = origRead
		writeWorkspaceSyncSentinel = origWrite
		listLiveSessions = origSessions
		listProjectContainers = origContainers
		workspaceNoticeWriter = origNotice
	})

	stageFakeLimaSSHConfig(t, "bubble-testshell-0000000000000000")

	observed := &workspacePopulateProbe{notice: &bytes.Buffer{}}
	workspaceNoticeWriter = observed.notice

	listLiveSessions = func(vmName string) ([]string, error) {
		observed.liveSessionCalls++
		return observed.liveSessions, nil
	}
	listProjectContainers = func(vmName string) ([]ContainerRow, error) {
		observed.stackProbeCalls++
		return observed.stackRows, nil
	}
	probeWorkspaceState = func(vmName string, cfg config.Config, workspaceDest string) (workspaceState, error) {
		return state, nil
	}
	workspaceSyncSentinelPresent = func(vmName string, cfg config.Config) (bool, error) {
		return sentinelPresent, nil
	}
	writeWorkspaceSyncSentinel = func(vmName string, cfg config.Config) error {
		observed.sentinelPuts++
		return nil
	}
	runRsyncPush = func(args ...string) ([]byte, error) {
		observed.pushCount++
		observed.noticeLenAtPush = observed.notice.Len()
		return []byte(""), nil
	}
	runShellExec = func(name string, args ...string) ([]byte, error) {
		switch {
		case len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME":
			return []byte("/home/testuser\n"), nil
		case len(args) >= 1 && args[0] == "mkdir":
			return []byte(""), nil
		case len(args) >= 2 && args[0] == "sudo" && args[1] == "chown":
			observed.chownArgs = args
			return []byte(""), nil
		case isLivenessProbe(args):
			observed.livenessProbeArgs = append(observed.livenessProbeArgs, args)
			if label, ok := exportProbeLabel(args); ok {
				if observed.liveExportProject != "" && label == observed.liveExportProject {
					return []byte("c0ffeec0ffee\n"), nil
				}
				return []byte(""), nil
			}
			return []byte(""), nil
		}
		t.Fatalf("unexpected runShellExec args: %v", args)
		return nil, nil
	}

	return observed
}

func TestEnsureWorkspacePopulated_AbsentSyncs(t *testing.T) {
	routeShellOutputToShellExec(t)
	observed := stubWorkspacePopulateSeams(t, workspaceAbsent, false)
	cfg := syncWorkspaceTestConfig(t)
	observed.liveSessions = []string{cfg.Name}

	require.NoError(t, ensureWorkspacePopulated(cfg.Name, cfg, t.TempDir()))
	require.Equal(t, 1, observed.pushCount, "an absent workspace must be populated from the host")
	require.Equal(t, 1, observed.sentinelPuts, "the sync marker must be written only after the copy completes")
	require.Equal(t, 0, observed.liveSessionCalls,
		"a first-run populate has nothing to clobber, so it must not be refused by a live session")
	require.Equal(t, 0, observed.notice.Len(), "a first-run populate deletes nothing and must not warn")
}

func TestEnsureWorkspacePopulated_EmptySyncs(t *testing.T) {
	routeShellOutputToShellExec(t)
	observed := stubWorkspacePopulateSeams(t, workspaceEmpty, false)
	cfg := syncWorkspaceTestConfig(t)
	observed.liveSessions = []string{cfg.Name}

	require.NoError(t, ensureWorkspacePopulated(cfg.Name, cfg, t.TempDir()))
	require.Equal(t, 1, observed.pushCount, "an empty workspace must be populated from the host")
	require.Equal(t, 1, observed.sentinelPuts)
	require.Equal(t, 0, observed.liveSessionCalls,
		"an empty workspace holds no session's work, so the refusal must not fire on it")
}

func TestEnsureWorkspacePopulated_PopulatedWithoutSentinelSyncsOnce(t *testing.T) {
	routeShellOutputToShellExec(t)
	observed := stubWorkspacePopulateSeams(t, workspacePopulated, false)
	cfg := syncWorkspaceTestConfig(t)
	projectDir := t.TempDir()

	require.NoError(t, ensureWorkspacePopulated(cfg.Name, cfg, projectDir))
	require.Equal(t, 1, observed.pushCount,
		"a workspace left by an interrupted sync, or by a sandbox built before the marker existed, must be populated exactly once more")
	require.Equal(t, 1, observed.sentinelPuts, "after that single catch-up copy the workspace must be marked and then persist")
}

func TestEnsureWorkspacePopulated_CatchUpRefusedUnderLiveSession(t *testing.T) {
	observed := stubWorkspacePopulateSeams(t, workspacePopulated, false)
	cfg := syncWorkspaceTestConfig(t)
	observed.liveSessions = []string{cfg.Name}

	err := ensureWorkspacePopulated(cfg.Name, cfg, t.TempDir())
	require.Error(t, err,
		"the catch-up copy overwrites a workspace a live session is editing")
	require.Equal(t, 0, observed.pushCount, "the refusal must land before any deletion")
	require.Equal(t, 0, observed.sentinelPuts, "no copy ran, so nothing may be marked durable")
	require.Equal(t, 0, observed.notice.Len(),
		"a refused entry must not warn about a deletion that did not happen")
	require.Contains(t, err.Error(), "bubble: error:")
	require.NotContains(t, err.Error(), "refusing to reset",
		"the user ran bubble shell — the remediation must be the one that fits what they typed")
}

func TestEnsureWorkspacePopulated_CatchUpRefusedUnderRunningComposeStack(t *testing.T) {
	t.Run("this project's running stack refuses the copy, silently", func(t *testing.T) {
		routeShellOutputToShellExec(t)
		observed := stubWorkspacePopulateSeams(t, workspacePopulated, false)
		cfg := syncWorkspaceTestConfig(t)
		observed.stackRows = []ContainerRow{{Project: network.ComposeProject(cfg.Name), Service: "db"}}

		err := ensureWorkspacePopulated(cfg.Name, cfg, t.TempDir())
		require.Error(t, err,
			"the catch-up copy deletes the bind-mount sources a running stack holds open")
		require.Contains(t, err.Error(), "bubble: error:")
		require.Contains(t, err.Error(), "bubble compose down",
			"the user must be told the one command that unblocks the entry")
		require.NotContains(t, err.Error(), "refusing to reset",
			"the user ran an entry, not a reset — the remediation must fit what they typed")
		require.Positive(t, observed.stackProbeCalls, "the guard must have consulted the container listing at all")

		require.Equal(t, 0, observed.pushCount, "the refusal must land before any deletion")
		require.Equal(t, 0, observed.sentinelPuts, "no copy ran, so nothing may be marked durable")
		require.Equal(t, 0, observed.notice.Len(),
			"a refused entry must not warn about a deletion that did not happen")
	})

	t.Run("a sibling project's stack on the shared VM blocks nothing", func(t *testing.T) {
		routeShellOutputToShellExec(t)
		observed := stubWorkspacePopulateSeams(t, workspacePopulated, false)
		cfg := syncWorkspaceTestConfig(t)
		observed.stackRows = []ContainerRow{{Project: network.ComposeProject("bubble-otherproj-ffffffffffffffff"), Service: "db"}}

		require.NoError(t, ensureWorkspacePopulated(cfg.Name, cfg, t.TempDir()),
			"a co-tenant's stack holds none of this workspace open, so this entry must proceed")
		require.Equal(t, 1, observed.pushCount, "the upgrade population must still happen")
		require.Equal(t, 1, observed.sentinelPuts)
		require.Positive(t, observed.noticeLenAtPush,
			"the warning must reach stderr before the first deletion, not after it")
	})
}

func TestEnsureWorkspacePopulated_CatchUpRefusedUnderLiveExport(t *testing.T) {
	t.Run("an in-flight export for this project refuses the copy, silently", func(t *testing.T) {
		routeShellOutputToShellExec(t)
		observed := stubWorkspacePopulateSeams(t, workspacePopulated, false)
		cfg := syncWorkspaceTestConfig(t)
		observed.liveExportProject = cfg.Name

		err := ensureWorkspacePopulated(cfg.Name, cfg, t.TempDir())
		require.Error(t, err,
			"the catch-up copy would delete the tree an export is reading")
		require.Contains(t, err.Error(), "bubble: error:")
		require.Contains(t, err.Error(), "export",
			"the refusal must name the work the user has to wait for")
		require.NotContains(t, err.Error(), "refusing to reset",
			"the user ran an entry, not a reset — the remediation must fit what they typed")
		require.NotEmpty(t, observed.livenessProbeArgs, "the guard must have issued the export probe at all")
		require.Equal(t, 0, observed.pushCount, "the refusal must land before any deletion")
		require.Equal(t, 0, observed.sentinelPuts, "no copy ran, so nothing may be marked durable")
		require.Equal(t, 0, observed.notice.Len(),
			"a refused entry must not warn about a deletion that did not happen")
	})

	t.Run("a sibling project's export on the shared VM blocks nothing", func(t *testing.T) {
		routeShellOutputToShellExec(t)
		observed := stubWorkspacePopulateSeams(t, workspacePopulated, false)
		cfg := syncWorkspaceTestConfig(t)
		observed.liveExportProject = "bubble-otherproj-ffffffffffffffff"

		require.NoError(t, ensureWorkspacePopulated(cfg.Name, cfg, t.TempDir()),
			"a co-tenant's export reads none of this workspace, so this entry must proceed")
		require.Equal(t, 1, observed.pushCount, "the upgrade population must still happen")
		require.Equal(t, 1, observed.sentinelPuts)
		require.Positive(t, observed.noticeLenAtPush,
			"the warning must reach stderr before the first deletion, not after it")
	})
}

func TestEnsureWorkspacePopulated_CatchUpAnnouncesBeforeCopy(t *testing.T) {
	routeShellOutputToShellExec(t)
	observed := stubWorkspacePopulateSeams(t, workspacePopulated, false)
	cfg := syncWorkspaceTestConfig(t)
	observed.liveSessions = []string{"bubble-otherproj-ffffffffffffffff"}

	require.NoError(t, ensureWorkspacePopulated(cfg.Name, cfg, t.TempDir()))
	require.Equal(t, 1, observed.pushCount, "a sibling project's session must not block this project's catch-up copy")
	require.Equal(t, 1, observed.sentinelPuts)
	require.Greater(t, observed.noticeLenAtPush, 0,
		"the warning must reach stderr before the first deletion, not after it")
	require.Contains(t, observed.notice.String(), "bubble: warning:")
	require.Contains(t, observed.notice.String(), "discard")
}

func TestEnsureWorkspacePopulated_RaceResolvesToOneCopy(t *testing.T) {
	routeShellOutputToShellExec(t)
	observed := stubWorkspacePopulateSeams(t, workspacePopulated, false)
	cfg := syncWorkspaceTestConfig(t)
	observed.liveSessions = []string{cfg.Name}

	origRead := workspaceSyncSentinelPresent
	t.Cleanup(func() { workspaceSyncSentinelPresent = origRead })
	reads := 0
	workspaceSyncSentinelPresent = func(vmName string, cfg config.Config) (bool, error) {
		reads++
		return reads > 1, nil
	}

	require.NoError(t, ensureWorkspacePopulated(cfg.Name, cfg, t.TempDir()))
	require.Greater(t, reads, 1,
		"the populate decision must be re-taken under the lock, or the loser copies over the winner's result")
	require.Equal(t, 0, observed.pushCount,
		"the process that loses the race must copy nothing — its copy would delete everything the winner just put there")
	require.Equal(t, 0, observed.sentinelPuts)
	require.Equal(t, 0, observed.liveSessionCalls,
		"the re-probe found the workspace marked, so this is the resume path and must not be refused")
	require.Equal(t, 0, observed.notice.Len())
	require.Equal(t, []string{"sudo", "chown", "-Rh", "--from=0", "1001:1001", "/home/testuser/workspace"}, observed.chownArgs,
		"the loser falls through to ownership normalization, exactly as a plain resume does")
}

func TestEnsureWorkspacePopulated_PopulatedWithSentinelOnlyRepairsRootOwnedFiles(t *testing.T) {
	routeShellOutputToShellExec(t)
	observed := stubWorkspacePopulateSeams(t, workspacePopulated, true)
	cfg := syncWorkspaceTestConfig(t)
	observed.liveSessions = []string{cfg.Name}

	require.NoError(t, ensureWorkspacePopulated(cfg.Name, cfg, t.TempDir()))
	require.Equal(t, 0, observed.pushCount, "a confirmed-populated workspace must never be pushed over")
	require.Equal(t, 0, observed.sentinelPuts, "no copy ran, so there is nothing new to mark")
	require.Equal(t, 0, observed.liveSessionCalls,
		"a marked, populated workspace is copied over by nothing, so a second concurrent session must not be refused")
	require.Equal(t, []string{"sudo", "chown", "-Rh", "--from=0", "1001:1001", "/home/testuser/workspace"}, observed.chownArgs,
		"resume repairs root-owned files left by service containers, but must leave files owned by a service uid alone")
}

func referenceGraphFromSources(t *testing.T, sources map[string]string) map[string][]string {
	t.Helper()

	fset := token.NewFileSet()
	refs := map[string]map[string]bool{}

	var inspect func(enclosing string, tree ast.Node)
	inspect = func(enclosing string, tree ast.Node) {
		ast.Inspect(tree, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.SelectorExpr:
				inspect(enclosing, node.X)
				return false
			case *ast.Ident:
				if refs[node.Name] == nil {
					refs[node.Name] = map[string]bool{}
				}
				refs[node.Name][enclosing] = true
			}
			return true
		})
	}

	names := make([]string, 0, len(sources))
	for name := range sources {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		file, err := parser.ParseFile(fset, name, sources[name], parser.SkipObjectResolution)
		require.NoError(t, err, "could not parse %s", name)

		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Body == nil {
					continue
				}
				inspect(d.Name.Name, d.Body)
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					value, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for i, ident := range value.Names {
						if i >= len(value.Values) {
							continue
						}
						inspect(ident.Name, value.Values[i])
					}
				}
			}
		}
	}

	graph := map[string][]string{}
	for ident, enclosing := range refs {
		out := make([]string, 0, len(enclosing))
		for name := range enclosing {
			out = append(out, name)
		}
		sort.Strings(out)
		graph[ident] = out
	}
	return graph
}

func packageReferenceGraph(t *testing.T) map[string][]string {
	t.Helper()

	entries, err := os.ReadDir(".")
	require.NoError(t, err)

	sources := map[string]string{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		data, err := os.ReadFile(name)
		require.NoError(t, err, "could not read %s", name)
		sources[name] = string(data)
	}

	return referenceGraphFromSources(t, sources)
}

func TestWorkspaceCopyAlwaysMarks_SourceInvariant(t *testing.T) {
	graph := packageReferenceGraph(t)

	require.Equal(t, []string{"populateWorkspace"}, graph["syncWorkspace"],
		"a copy that is not followed by the completion marker leaves the workspace in the pair the next entry reads as needing population, and that population is an unconfirmed rsync --delete over whatever the previous session produced. Route the copy through populateWorkspace so the marker cannot be skipped, or add a second named primitive with its own marker policy and extend this test's allowed set in the same commit. The set covers every mention of the identifier and not merely direct calls, so assigning syncWorkspace to a variable trips this too.")

	require.Equal(t, []string{"copyAddedRepoLocked", "syncWorkspace"}, graph["syncDir"],
		"every copy into the sandbox must go through a primitive that records its own completion marker: syncWorkspace for the main repo, copyAddedRepoLocked for each added repo. Extend this test's allowed set in the same commit if a third is genuinely needed.")
	require.Equal(t, []string{"copyAddedRepo"}, graph["copyAddedRepoLocked"],
		"an added repo may be writable and exported, so its copy must hold the workspace lock that export takes; only copyAddedRepo takes it")

	require.Equal(t, []string{"syncDir"}, graph["runRsyncPush"],
		"the host-to-workspace push must stay inside syncDir so there is exactly one argv builder and one ignore filter. A second push site can copy without marking and without the ignore rules. Extend this test's allowed set in the same commit if a second primitive is genuinely needed. The set covers every mention of the identifier and not merely direct calls, so assigning runRsyncPush to a variable trips this too.")
}

func TestPackageReferenceGraph_AttributesFunctionLiteralVarBodies(t *testing.T) {
	graph := referenceGraphFromSources(t, map[string]string{
		"wrapper.go": "package vm\n\nvar wrapped = func() error { return syncWorkspace() }\n",
	})

	require.Equal(t, []string{"wrapped"}, graph["syncWorkspace"],
		"a package-level function variable is the declaration form of six existing seams in this package, so a copy site written that way must be attributed to the variable's name rather than skipped")
}

func TestPackageReferenceGraph_CatchesEveryEvadingIdiom(t *testing.T) {
	const routed = `package vm

func populateWorkspace() error {
	if err := syncWorkspace(); err != nil {
		return err
	}
	return writeWorkspaceSyncSentinel()
}

func syncWorkspace() error {
	return runRsyncPush()
}
`

	cases := []struct {
		name        string
		source      string
		guarded     string
		declaration string
		caught      bool
		allowed     []string
	}{
		{
			name:        "package-level function variable calling the copy primitive",
			source:      "package vm\n\nvar verifierSneakyCopy = func() error { return syncWorkspace() }\n",
			guarded:     "syncWorkspace",
			declaration: "verifierSneakyCopy",
			caught:      true,
			allowed:     []string{"populateWorkspace"},
		},
		{
			name:        "package-level function variable calling the rsync push",
			source:      "package vm\n\nvar verifierSneakyPush = func(args ...string) ([]byte, error) { return runRsyncPush(args...) }\n",
			guarded:     "runRsyncPush",
			declaration: "verifierSneakyPush",
			caught:      true,
			allowed:     []string{"syncWorkspace"},
		},
		{
			name:        "indirection through a local variable",
			source:      "package vm\n\nfunc sneakyLocalCopy() error {\n\tcopyHostTree := syncWorkspace\n\treturn copyHostTree()\n}\n",
			guarded:     "syncWorkspace",
			declaration: "sneakyLocalCopy",
			caught:      true,
			allowed:     []string{"populateWorkspace"},
		},
		{
			name:        "a method body on a package-level type",
			source:      "package vm\n\ntype sneakyCopier struct{}\n\nfunc (s sneakyCopier) pushHostTree(args ...string) ([]byte, error) {\n\treturn runRsyncPush(args...)\n}\n",
			guarded:     "runRsyncPush",
			declaration: "pushHostTree",
			caught:      true,
			allowed:     []string{"syncWorkspace"},
		},
		{
			name:        "control: a comment mention and a selector position are not references",
			source:      "package vm\n\ntype holder struct{ syncWorkspace func() error }\n\n// syncWorkspace is named here in prose and nowhere else in this file.\nfunc mentionsOnly(h holder) error { return h.syncWorkspace() }\n",
			guarded:     "syncWorkspace",
			declaration: "mentionsOnly",
			caught:      false,
			allowed:     []string{"populateWorkspace"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			graph := referenceGraphFromSources(t, map[string]string{
				"routed.go":  routed,
				"evasion.go": tc.source,
			})

			if !tc.caught {
				require.NotContains(t, graph[tc.guarded], tc.declaration,
					"a graph that reports every mention proves as little as one that reports none: a prose mention and a field selector are not references to the package-level identifier")
				require.Equal(t, tc.allowed, graph[tc.guarded],
					"this source adds no copy site, so the invariant's allowed set must still be satisfied — otherwise the invariant fires on innocent code and gets deleted")
				return
			}

			require.Contains(t, graph[tc.guarded], tc.declaration,
				"this is a second copy or push site written in an idiom the package already uses; the graph must attribute it to the declaration that carries it")
			require.NotEqual(t, tc.allowed, graph[tc.guarded],
				"attributing the reference is not enough: the invariant compares against an exact allowed set, so the evasion must also break that comparison or it ships")
		})
	}

	t.Run("a source referencing neither guarded identifier yields an empty set", func(t *testing.T) {
		graph := referenceGraphFromSources(t, map[string]string{
			"unrelated.go": "package vm\n\nfunc unrelated() int { return 1 }\n",
		})

		require.Empty(t, graph["syncWorkspace"],
			"a missing identifier must map to nothing rather than to a set that happens to match")
		require.NotEqual(t, []string{"populateWorkspace"}, graph["syncWorkspace"],
			"the invariant compares against a one-element slice, so a graph that saw nothing must fail it loudly instead of passing vacuously")
	})
}

func TestWriteWorkspaceSyncSentinel_PathIsOutsideWorkspace(t *testing.T) {
	routeShellOutputToShellExec(t)
	origExec := runShellExec
	t.Cleanup(func() { runShellExec = origExec })

	cfg := syncWorkspaceTestConfig(t)

	var script string
	runShellExec = func(name string, args ...string) ([]byte, error) {
		if len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME" {
			return []byte("/home/testuser\n"), nil
		}
		require.Equal(t, []string{"sudo", "sh", "-c"}, args[:3])
		script = args[3]
		return []byte(""), nil
	}

	require.NoError(t, writeWorkspaceSyncSentinel(cfg.Name, cfg))

	workspaceDest := "/home/testuser/" + workspaceRelPathFor(cfg.Name, cfg)
	sentinelPath := workspaceSentinelPathFor("/home/testuser", cfg)

	require.Contains(t, script, sentinelPath)
	require.False(t, strings.HasPrefix(sentinelPath, workspaceDest+"/"),
		"a marker inside the workspace is captured by the export untracked-file scan and is visible to the agent")
	require.NotEqual(t, workspaceDest, sentinelPath)
}

func TestEnterShell_ResumeCallOrderIsImageProbeChownShell(t *testing.T) {
	routeShellOutputToShellExec(t)
	origShell := runContainerShell
	origExec := runShellExec
	origPush := runRsyncPush
	origProbe := probeWorkspaceState
	origRead := workspaceSyncSentinelPresent
	origWrite := writeWorkspaceSyncSentinel
	stubClearSentinel(t)
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		runRsyncPush = origPush
		probeWorkspaceState = origProbe
		workspaceSyncSentinelPresent = origRead
		writeWorkspaceSyncSentinel = origWrite
	})

	stageFakeLimaSSHConfig(t, "bubble-testshell-0000000000000000")

	cfg := syncWorkspaceTestConfig(t)

	var order []string
	var chownArgs []string
	probeWorkspaceState = func(vmName string, cfg config.Config, workspaceDest string) (workspaceState, error) {
		order = append(order, "probe")
		return workspacePopulated, nil
	}
	workspaceSyncSentinelPresent = func(vmName string, cfg config.Config) (bool, error) { return true, nil }
	writeWorkspaceSyncSentinel = func(vmName string, cfg config.Config) error {
		t.Fatal("no copy ran on the resume path, so the sync marker must not be rewritten")
		return nil
	}
	runRsyncPush = func(args ...string) ([]byte, error) {
		t.Fatal("re-entering a populated, sync-confirmed workspace must not push over it")
		return nil, nil
	}

	runShellExec = func(name string, args ...string) ([]byte, error) {
		switch {
		case len(args) >= 4 && args[2] == "network" && args[3] == "inspect":
			return []byte("no such object"), fakeExitError(1)
		case len(args) >= 3 && args[0] == "sudo" && args[1] == "nerdctl" && args[2] == "ps":
			return []byte(""), nil
		case len(args) >= 3 && args[0] == "sudo" && args[1] == "nerdctl" && args[2] == "image":
			order = append(order, "image")
			return []byte("ok"), nil
		case len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME":
			order = append(order, "home")
			return []byte("/home/testuser\n"), nil
		case len(args) >= 2 && args[0] == "sudo" && args[1] == "chown":
			order = append(order, "chown")
			chownArgs = args
			return []byte("ok"), nil
		}
		t.Fatalf("unexpected runShellExec args: %v", args)
		return nil, nil
	}

	runContainerShell = func(vmName string, cfg config.Config, networkName string, stdin io.Reader, stdout, stderr io.Writer) error {
		order = append(order, "shell")
		return nil
	}

	err := EnterShell("bubble-testshell-0000000000000000", cfg, t.TempDir(), "")
	require.NoError(t, err)

	require.Equal(t, []string{"image", "home", "probe", "chown", "shell"}, order,
		"the absence of any copy step between the probe and the shell is the point of this assertion")
	require.Contains(t, chownArgs, "-Rh",
		"this recursive chown runs as guest root over a tree the sandboxed agent controls; without -h it would follow an agent-planted symlink and change ownership outside the workspace")
}

func TestWorkspaceDestFor_IgnoresLimaWarnings(t *testing.T) {
	orig := runShellOutput
	t.Cleanup(func() { runShellOutput = orig })
	runShellOutput = func(string, ...string) ([]byte, []byte, error) {
		return []byte("/home/lima\n"), []byte("time=now level=warning msg=noise\n"), nil
	}
	cfg := syncWorkspaceTestConfig(t)

	dest, err := workspaceDestFor(cfg.Name, cfg)
	require.NoError(t, err)
	require.Equal(t, "/home/lima/"+config.VMWorkspaceDir, dest)
}

func stubUnfinishedCopy(t *testing.T, unfinished bool) {
	t.Helper()
	orig := workspaceCopyUnfinished
	t.Cleanup(func() { workspaceCopyUnfinished = orig })
	workspaceCopyUnfinished = func(string, config.Config) (bool, error) { return unfinished, nil }
}

func TestEnsureWorkspacePopulated_EmptyMarkedWorkspaceIsResumed(t *testing.T) {
	routeShellOutputToShellExec(t)
	observed := stubWorkspacePopulateSeams(t, workspaceEmpty, true)
	cfg := syncWorkspaceTestConfig(t)

	require.NoError(t, ensureWorkspacePopulated(cfg.Name, cfg, t.TempDir()))
	require.Zero(t, observed.pushCount)
}

func TestWorkspaceMarker_CopyLifecycleInARealShell(t *testing.T) {
	home := t.TempDir()
	cfg := syncWorkspaceTestConfig(t)
	origExec, origOutput := runShellExec, runShellOutput
	t.Cleanup(func() { runShellExec, runShellOutput = origExec, origOutput })
	run := func(args []string) ([]byte, error) {
		if args[0] == "sudo" {
			args = args[1:]
		}
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Env = append(os.Environ(), "HOME="+home)
		return cmd.Output()
	}
	runShellExec = func(_ string, args ...string) ([]byte, error) { return run(args) }
	runShellOutput = func(_ string, args ...string) ([]byte, []byte, error) {
		out, err := run(args)
		return out, nil, err
	}
	requireState := func(marked, unfinished bool) {
		t.Helper()
		gotMarked, err := workspaceSyncSentinelPresent(cfg.Name, cfg)
		require.NoError(t, err)
		require.Equal(t, marked, gotMarked)
		gotUnfinished, err := workspaceCopyUnfinished(cfg.Name, cfg)
		require.NoError(t, err)
		require.Equal(t, unfinished, gotUnfinished)
	}

	requireState(false, false)
	require.NoError(t, refuseUnfinishedWorkspace(cfg.Name, cfg), "a sandbox from an older bubble must stay exportable")
	require.NoError(t, clearWorkspaceSyncSentinel(cfg.Name, cfg))
	requireState(false, true)
	require.ErrorContains(t, refuseUnfinishedWorkspace(cfg.Name, cfg), "did not finish")
	require.NoError(t, writeWorkspaceSyncSentinel(cfg.Name, cfg))
	requireState(true, false)

	copying := filepath.Join(home, workspaceSentinelDirName, cfg.Name+workspaceCopyingSuffix)
	require.NoError(t, os.WriteFile(copying, nil, 0o644))
	requireState(true, false)

	commit := strings.Repeat("a", 40)
	got, err := recordedWorkspaceCommit(cfg.Name, cfg)
	require.NoError(t, err)
	require.Empty(t, got)
	require.NoError(t, recordWorkspaceCommit(cfg.Name, cfg, commit))
	got, err = recordedWorkspaceCommit(cfg.Name, cfg)
	require.NoError(t, err)
	require.Equal(t, commit, got)
	require.NoError(t, clearWorkspaceSyncSentinel(cfg.Name, cfg))
	got, err = recordedWorkspaceCommit(cfg.Name, cfg)
	require.NoError(t, err)
	require.Empty(t, got, "a new copy must not inherit the previous copy's commit")
}

func TestEnsureWorkspacePopulated_NotesAMovedHostCommit(t *testing.T) {
	projectDir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.email=t@example.com", "-c", "user.name=t", "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "one"},
	} {
		out, err := exec.Command("git", append([]string{"-C", projectDir}, args...)...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	head, err := hostGitHEAD(projectDir)
	require.NoError(t, err)
	older := strings.Repeat("a", 40)

	for name, tc := range map[string]struct {
		copied string
		err    error
		noted  bool
	}{
		"same commit":     {copied: head},
		"moved":           {copied: older, noted: true},
		"not recorded":    {},
		"not a commit":    {copied: "\x1b[2Jevil"},
		"unreadable file": {err: errors.New("boom")},
	} {
		t.Run(name, func(t *testing.T) {
			observed := stubWorkspacePopulateSeams(t, workspacePopulated, true)
			orig := recordedWorkspaceCommit
			t.Cleanup(func() { recordedWorkspaceCommit = orig })
			recordedWorkspaceCommit = func(string, config.Config) (string, error) { return tc.copied, tc.err }
			cfg := syncWorkspaceTestConfig(t)

			require.NoError(t, ensureWorkspacePopulated(cfg.Name, cfg, projectDir))
			require.Zero(t, observed.pushCount)
			if !tc.noted {
				require.Empty(t, observed.notice.String())
				return
			}
			require.Contains(t, observed.notice.String(), older[:12])
			require.Contains(t, observed.notice.String(), head[:12])
			require.Contains(t, observed.notice.String(), "bubble reset")
		})
	}
}
