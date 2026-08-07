package vm

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"bubble/internal/config"
	"bubble/internal/logging"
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

// buildContainerRunArgsTestConfig carries an explicit two-preset selection.
// Credential mounts only exist when presets are selected (D-10), so the argv
// equality tests below must name a selection to have any -v entries at all.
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

// buildContainerRunArgs returns an error since D-30; the argv-shape tests below
// assert on the argv, so they go through this helper rather than each restating
// the error check.
func mustRunArgs(t *testing.T, vmName, vmWorkspacePath string, cfg config.Config, terminalEnv []string, networkName string) []string {
	t.Helper()
	args, err := buildContainerRunArgs(vmName, vmWorkspacePath, cfg, terminalEnv, networkName)
	require.NoError(t, err)
	return args
}

// D-30: a sandbox that cannot build its mount set must refuse to launch rather
// than launch without credential persistence (T-19-20). The selection is
// non-empty, so MountSetFor consults the run-user-ids cache — which is absent.
func TestBuildContainerRunArgs_MountSetErrorAborts(t *testing.T) {
	cfg := config.Config{Name: "bubble-x", SandboxDir: t.TempDir(), ContainerdUser: "wanderer"}
	cfg.Presets = []preset.Preset{
		preset.New("claude-ish", []preset.Mount{
			{Path: ".claude", Kind: "dir", Mode: "0700"},
		}, nil, "echo claude", "", "claude-ish", []byte("name: claude-ish\n")),
	}

	args, err := buildContainerRunArgs("bubble-x", "/home/vmuser/workspace", cfg, nil, "")

	require.Error(t, err, "a mount set that cannot be built must abort the launch, not degrade it")
	require.Nil(t, args, "no argv may be returned — an argv missing its -v entries is the half-provisioned sandbox this guards against")
	require.Contains(t, err.Error(), "bubble: error:")
}

func bareRunArgsTestConfig(t *testing.T, name, user string) config.Config {
	t.Helper()
	cfg := config.Config{Name: name, SandboxDir: t.TempDir(), ContainerdUser: user}
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))
	return cfg
}

// D-10, at the argv boundary: no --preset means no credential bind mounts.
func TestBuildContainerRunArgs_BareDefault(t *testing.T) {
	cfg := bareRunArgsTestConfig(t, "bubble-x", "wanderer")
	args := mustRunArgs(t, "bubble-x", "/home/vmuser/workspace", cfg, nil, "")

	require.Equal(t, []string{
		"shell", "bubble-x", "--",
		"sudo", "nerdctl", "run", "--rm", "-it",
		"--runtime", "runsc",
		"--security-opt=no-new-privileges",
		"--user", "wanderer",
		"-v", "/home/vmuser/workspace:/home/wanderer/bubble",
		"-w", "/home/wanderer/bubble",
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
	cfg := config.Config{Name: "bubble-testshell-0000000000000000", ContainerdUser: "wanderer"}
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
	cfg := config.Config{Name: "bubble-testshell-0000000000000000", ContainerdUser: "wanderer"}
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
		"sudo", "nerdctl", "run", "--rm", "-it",
		"--runtime", "runsc",
		"--security-opt=no-new-privileges",
		"--user", "wanderer",
		"-v", "/home/wanderer/.cursor:/home/wanderer/.cursor",
		"-v", "/home/wanderer/.config/cursor:/home/wanderer/.config/cursor",
		"-v", "/home/wanderer/.claude:/home/wanderer/.claude",
		"-v", "/home/wanderer/.claude.json:/home/wanderer/.claude.json",
		"-v", "/home/vmuser/workspace:/home/wanderer/bubble",
		"-w", "/home/wanderer/bubble",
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
		"sudo", "nerdctl", "run", "--rm", "-it",
		"--runtime", "runsc",
		"--security-opt=no-new-privileges",
		"--user", "wanderer",
		"-v", "/home/wanderer/.cursor:/home/wanderer/.cursor",
		"-v", "/home/wanderer/.config/cursor:/home/wanderer/.config/cursor",
		"-v", "/home/wanderer/.claude:/home/wanderer/.claude",
		"-v", "/home/wanderer/.claude.json:/home/wanderer/.claude.json",
		"-v", "/home/vmuser/workspace:/home/wanderer/bubble",
		"-w", "/home/wanderer/bubble",
		"--label", "bubble.session=bubble-x",
		"bubble-agent",
		"bash", "-l",
	}, args, "an empty networkName must yield the pre-change default argv byte-for-byte")
}

func TestResolveShellNetwork_ExplicitFlagEnsuresNetworkAndReturnsName(t *testing.T) {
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

	cfg := config.Config{Name: "bubble-foo-0000000000000000"}
	name, err := resolveShellNetwork("bubble-foo-0000000000000000", cfg, "")
	require.NoError(t, err)
	require.Equal(t, networkNameFor(cfg.Name), name, "auto-join returns the derived project network name")
	require.Equal(t, []string{"inspect", "cat", "copy", "cp"}, order,
		"an existing derived network is inspected then loopback-patched")
	require.NotContains(t, order, "create", "auto-join must patch-but-never-create")
}

func TestResolveShellNetwork_AutoJoinMissingReturnsEmpty(t *testing.T) {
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

	cfg := config.Config{Name: "bubble-foo-0000000000000000"}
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

	cfg := config.Config{Name: "bubble-foo-0000000000000000", ContainerdUser: "wanderer"}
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

	cfg := config.Config{Name: "bubble-foo-0000000000000000", ContainerdUser: "wanderer"}
	err := probeNetworkReachable("bubble-foo-0000000000000000", cfg, "bubble-foo_default")
	require.NoError(t, err, "a healthy loopback-up network with no peers is benign (D-05)")
}

func TestProbeNetworkReachable_UnrecognizedFailureWraps(t *testing.T) {
	origShell := runShellExec
	t.Cleanup(func() { runShellExec = origShell })

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("some unrelated nerdctl failure"), fakeExitError(1)
	}

	cfg := config.Config{Name: "bubble-foo-0000000000000000", ContainerdUser: "wanderer"}
	err := probeNetworkReachable("bubble-foo-0000000000000000", cfg, "bubble-foo_default")
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to probe sandbox network reachability")
	require.Contains(t, err.Error(), "some unrelated nerdctl failure")
}

func TestEnterShell_ProbeFailureAbortsBeforeAttach(t *testing.T) {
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
	require.Equal(t, networkNameFor(cfg.Name), probedNet, "the probe must run against the resolved network before attach")
	require.Equal(t, networkNameFor(cfg.Name), attachedNet)
}

func TestBuildContainerRunArgs_NoNameFlag(t *testing.T) {
	cfg := buildContainerRunArgsTestConfig(t, "bubble-x", "wanderer")
	args := mustRunArgs(t, "bubble-x", "/home/vmuser/workspace", cfg, nil, "")

	for _, a := range args {
		require.NotEqual(t, "--name", a)
	}
}

func TestBuildContainerRunArgs_WorkspaceMountNotReadOnly(t *testing.T) {
	cfg := buildContainerRunArgsTestConfig(t, "bubble-x", "wanderer")
	args := mustRunArgs(t, "bubble-x", "/home/vmuser/workspace", cfg, nil, "")

	require.Contains(t, args, "/home/vmuser/workspace:/home/wanderer/bubble")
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

	require.NotContains(t, args, "-e")
}

func TestBuildContainerRunArgs_PassesThroughTerminalEnv(t *testing.T) {
	cfg := buildContainerRunArgsTestConfig(t, "bubble-x", "wanderer")
	args := mustRunArgs(t, "bubble-x", "/home/vmuser/workspace", cfg,
		[]string{"TERM=xterm-256color", "TERM_PROGRAM=iTerm.app"}, "")

	require.Equal(t, []string{
		"shell", "bubble-x", "--",
		"sudo", "nerdctl", "run", "--rm", "-it",
		"--runtime", "runsc",
		"--security-opt=no-new-privileges",
		"--user", "wanderer",
		"-e", "TERM=xterm-256color",
		"-e", "TERM_PROGRAM=iTerm.app",
		"-v", "/home/wanderer/.cursor:/home/wanderer/.cursor",
		"-v", "/home/wanderer/.config/cursor:/home/wanderer/.config/cursor",
		"-v", "/home/wanderer/.claude:/home/wanderer/.claude",
		"-v", "/home/wanderer/.claude.json:/home/wanderer/.claude.json",
		"-v", "/home/vmuser/workspace:/home/wanderer/bubble",
		"-w", "/home/wanderer/bubble",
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

	require.Contains(t, wanderer, "/home/vmuser/workspace:/home/wanderer/bubble")
	require.Contains(t, other, "/home/vmuser/workspace:/home/other/bubble")

	require.Contains(t, wanderer, "/home/wanderer/bubble")
	require.Contains(t, other, "/home/other/bubble")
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

func TestRunContainerShell_MakeRawFailureKillsAndWaitsStartedProcess(t *testing.T) {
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

	cfg := config.Config{Name: "bubble-testshell-0000000000000000", ContainerdUser: "wanderer"}
	err := runContainerShell("bubble-testshell-0000000000000000", cfg, "", strings.NewReader(""), io.Discard, io.Discard)
	require.Error(t, err)
	require.Contains(t, err.Error(), "not a tty (test)")

	require.NotNil(t, capturedCmd)
	require.NotNil(t, capturedCmd.ProcessState, "the started process must be killed and waited on, not left running")
}

func TestEnterShell_SuccessPassesThroughStdIO(t *testing.T) {
	origShell := runContainerShell
	origExec := runShellExec
	origBuild := runBuildImage
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		runBuildImage = origBuild
	})

	runShellExec = func(name string, args ...string) ([]byte, error) {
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
	origShell := runContainerShell
	origExec := runShellExec
	origBuild := runBuildImage
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		runBuildImage = origBuild
	})

	runShellExec = func(name string, args ...string) ([]byte, error) {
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
	origShell := runContainerShell
	origExec := runShellExec
	origBuild := runBuildImage
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		runBuildImage = origBuild
	})

	runShellExec = func(name string, args ...string) ([]byte, error) {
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
	origShell := runContainerShell
	origExec := runShellExec
	origBuild := runBuildImage
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		runBuildImage = origBuild
	})

	runShellExec = func(name string, args ...string) ([]byte, error) {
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
	origShell := runContainerShell
	origExec := runShellExec
	origBuild := runBuildImage
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		runBuildImage = origBuild
	})

	runShellExec = func(name string, args ...string) ([]byte, error) {
		if len(args) >= 5 && args[0] == "sudo" && args[1] == "nerdctl" && args[2] == "image" && args[3] == "inspect" && args[4] == "bubble-agent" {
			return []byte("Error: no such object: bubble-agent"), fakeExitError(1)
		}
		if len(args) >= 4 && args[2] == "network" && args[3] == "inspect" {
			return []byte("no such object"), fakeExitError(1)
		}
		return []byte("ok"), nil
	}

	sandboxDir := t.TempDir()
	testCfg := config.Config{Name: "bubble-testshell-0000000000000000", SandboxDir: sandboxDir, ContainerdUser: "wanderer"}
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

	cfg := config.Config{Name: "bubble-testshell-0000000000000000", ContainerdUser: "wanderer"}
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
	require.Equal(t, IgnoreMatcher{excludes: []string{"foo/", "bar.log"}}, lines)
}

func TestBuildRsyncArgs_DefaultAndExtraExcludes(t *testing.T) {
	args := buildRsyncArgs(IgnoreMatcher{excludes: []string{"a/", "b/"}}, "/src/", "/dst/")
	require.Equal(t, []string{"rsync", "-a", "--delete", "--delete-excluded", "--exclude", "a/", "--exclude", "b/", "/src/", "/dst/"}, args)
}

func TestBuildRsyncArgs_DuplicatePatternPreservedUnchanged(t *testing.T) {
	args := buildRsyncArgs(IgnoreMatcher{excludes: []string{"node_modules/", "node_modules/"}}, "/src/", "/dst/")
	require.Equal(t, []string{"rsync", "-a", "--delete", "--delete-excluded", "--exclude", "node_modules/", "--exclude", "node_modules/", "/src/", "/dst/"}, args)
}

func TestGuardAgainstLiveSessionClobber_RefusesOnlyForSameProjectLabel(t *testing.T) {
	orig := listLiveSessions
	t.Cleanup(func() { listLiveSessions = orig })

	cfg := config.Config{Name: "bubble-testshell-0000000000000000", ContainerdUser: "wanderer"}

	listLiveSessions = func(vmName string) ([]string, error) {
		return []string{cfg.Name}, nil
	}
	err := guardAgainstLiveSessionClobber("bubble-testshell-0000000000000000", cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "already live in this directory")
	require.Contains(t, err.Error(), "overwritten by re-syncing")

	listLiveSessions = func(vmName string) ([]string, error) {
		return []string{"bubble-otherproj-ffffffffffffffff", "bubble-thirdproj-1111111111111111"}, nil
	}
	require.NoError(t, guardAgainstLiveSessionClobber("bubble-testshell-0000000000000000", cfg),
		"a live session belonging to a different project on the shared VM must not false-trigger the guard")

	listLiveSessions = func(vmName string) ([]string, error) {
		return nil, nil
	}
	require.NoError(t, guardAgainstLiveSessionClobber("bubble-testshell-0000000000000000", cfg),
		"no live sessions means the resync is safe")
}

func TestGuardAgainstLiveSessionClobber_PropagatesListError(t *testing.T) {
	orig := listLiveSessions
	t.Cleanup(func() { listLiveSessions = orig })

	listLiveSessions = func(vmName string) ([]string, error) {
		return nil, subprocess.WrapExitError("Failed to list live shared sessions", []byte("boom"), fakeExitError(1))
	}
	cfg := config.Config{Name: "bubble-testshell-0000000000000000"}
	err := guardAgainstLiveSessionClobber("bubble-testshell-0000000000000000", cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to list live shared sessions")
}

func TestEnterShell_RefusesSecondSameDirSessionBeforeDestructiveResync(t *testing.T) {
	origShell := runContainerShell
	origBuild := runBuildImage
	origList := listLiveSessions
	origPush := runRsyncPush
	t.Cleanup(func() {
		runContainerShell = origShell
		runBuildImage = origBuild
		listLiveSessions = origList
		runRsyncPush = origPush
	})

	cfg := syncWorkspaceTestConfig(t)
	runBuildImage = func(name string, cfg config.Config) error { return nil }
	origExec := runShellExec
	t.Cleanup(func() { runShellExec = origExec })
	runShellExec = func(name string, args ...string) ([]byte, error) { return []byte("ok"), nil }

	listLiveSessions = func(vmName string) ([]string, error) {
		return []string{cfg.Name}, nil
	}

	runRsyncPush = func(args ...string) ([]byte, error) {
		t.Fatal("SyncWorkspace must not run its destructive resync when a same-dir session is already live")
		return nil, nil
	}
	runContainerShell = func(vmName string, cfg config.Config, networkName string, stdin io.Reader, stdout, stderr io.Writer) error {
		t.Fatal("runContainerShell must not be reached when the guard refuses")
		return nil
	}

	err := EnterShell(cfg.Name, cfg, t.TempDir(), "")
	require.Error(t, err)
	require.Contains(t, err.Error(), "already live in this directory")
}

func syncWorkspaceTestConfig(t *testing.T) config.Config {
	t.Helper()
	sandboxDir := t.TempDir()
	cfg := config.Config{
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
	t.Cleanup(func() { runRsyncPush = orig })
	runRsyncPush = func(args ...string) ([]byte, error) { return []byte(""), nil }
}

func TestSyncWorkspace_CallOrderAndArgs(t *testing.T) {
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

	err := SyncWorkspace("bubble-testshell-0000000000000000", cfg, projectDir)
	require.NoError(t, err)

	require.Len(t, calls, 3)
	require.Equal(t, []string{"sh", "-c", "echo $HOME"}, calls[0])
	require.Equal(t, []string{"mkdir", "-p", "/home/testuser/workspace"}, calls[1])
	require.Equal(t, []string{"sudo", "chown", "-R", "1001:1001", "/home/testuser/workspace"}, calls[2])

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
	origExec := runShellExec
	origPush := runRsyncPush
	t.Cleanup(func() {
		runShellExec = origExec
		runRsyncPush = origPush
	})

	stageFakeLimaSSHConfig(t, "bubble-testshell-0000000000000000")

	projectDir := t.TempDir()

	cfg := config.Config{Name: "bubble-testshell-0000000000000000", ContainerdUser: "wanderer", SandboxDir: t.TempDir()}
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

	err := SyncWorkspace("bubble-testshell-0000000000000000", cfg, projectDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to sync project into sandbox")
	require.Contains(t, err.Error(), "rsync failed", "the real subprocess diagnostic text must survive into the wrapped error, not just the context string")
}

func TestEnterShell_CallOrderIsImageSyncShell(t *testing.T) {
	origShell := runContainerShell
	origExec := runShellExec
	origPush := runRsyncPush
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		runRsyncPush = origPush
	})

	stageFakeLimaSSHConfig(t, "bubble-testshell-0000000000000000")

	cfg := syncWorkspaceTestConfig(t)

	var order []string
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
			order = append(order, "sync")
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
	runRsyncPush = func(args ...string) ([]byte, error) {
		order = append(order, "sync")
		return []byte("ok"), nil
	}

	runContainerShell = func(vmName string, cfg config.Config, networkName string, stdin io.Reader, stdout, stderr io.Writer) error {
		order = append(order, "shell")
		return nil
	}

	err := EnterShell("bubble-testshell-0000000000000000", cfg, t.TempDir(), "")
	require.NoError(t, err)

	require.Equal(t, []string{"image", "sync", "sync", "sync", "sync", "shell"}, order)
}
