package vm

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"

	"github.com/creack/pty"
	"golang.org/x/term"

	"bubble/internal/config"
	"bubble/internal/logging"
	"bubble/internal/subprocess"
)

var newShellConfig = config.New
var runBuildImage = buildImage

var execCommand = exec.Command
var termMakeRaw = term.MakeRaw
var termRestore = term.Restore

var muteStderr = logging.MuteStderr
var unmuteStderr = logging.UnmuteStderr

func runWithTerminalRestoreOnPanic(fd int, oldState *term.State, fn func()) {
	defer func() {
		if r := recover(); r != nil {
			_ = termRestore(fd, oldState)
			panic(r)
		}
	}()
	fn()
}

var hostTerminalEnvVars = []string{"TERM", "TERM_PROGRAM", "TERM_PROGRAM_VERSION", "COLORTERM"}

func hostTerminalEnv() []string {
	var pairs []string
	for _, key := range hostTerminalEnvVars {
		if val, ok := os.LookupEnv(key); ok {
			pairs = append(pairs, key+"="+val)
		}
	}
	return pairs
}

func buildContainerRunArgs(name, vmWorkspacePath, runUser string, terminalEnv []string) []string {
	slog.Debug("entering sandbox shell", "name", name, "vmWorkspacePath", vmWorkspacePath, "runUser", runUser)
	home := "/home/" + runUser
	args := []string{
		"shell", name, "--",
		"sudo", "nerdctl", "run", "--rm", "-it",
		"--runtime", "runsc",
		"--security-opt=no-new-privileges",
		"--user", runUser,
	}
	for _, kv := range terminalEnv {
		args = append(args, "-e", kv)
	}
	args = append(args,
		"-v", home+"/.claude:"+home+"/.claude",
		"-v", home+"/.cursor:"+home+"/.cursor",
		"-v", home+"/.claude.json:"+home+"/.claude.json",
		"-v", vmWorkspacePath+":"+home+"/bubble",
		"-w", home+"/bubble",
		"bubble-agent",
		"bash", "-l",
	)
	return args
}

var runContainerShell = func(name string, stdin io.Reader, stdout, stderr io.Writer) error {
	homeOut, err := runShellExec(name, "sh", "-c", "echo $HOME")
	if err != nil {
		return subprocess.WrapExitError("Failed to resolve sandbox home directory", homeOut, err)
	}
	guestHome := strings.TrimSpace(string(homeOut))
	vmWorkspacePath := guestHome + "/" + config.VMWorkspaceDir

	cfg, cfgErr := newShellConfig(name)
	if cfgErr != nil {
		return cfgErr
	}

	args := buildContainerRunArgs(name, vmWorkspacePath, cfg.ContainerdUser, hostTerminalEnv())
	cmd := execCommand("limactl", args...)
	slog.Debug("exec", "argv", cmd.Args)

	ptmx, err := pty.Start(cmd)
	if err != nil {
		return err
	}
	defer func() { _ = ptmx.Close() }()

	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	winch <- syscall.SIGWINCH
	defer func() { signal.Stop(winch); close(winch) }()

	muteStderr()
	defer unmuteStderr()

	oldState, err := termMakeRaw(int(os.Stdin.Fd()))
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}
	defer func() {
		if restoreErr := termRestore(int(os.Stdin.Fd()), oldState); restoreErr != nil {
			fmt.Fprintf(os.Stderr, "bubble: warning: failed to restore terminal mode: %v\n", restoreErr)
		}
	}()

	go runWithTerminalRestoreOnPanic(int(os.Stdin.Fd()), oldState, func() {
		for range winch {
			_ = pty.InheritSize(os.Stdin, ptmx)
		}
	})
	go runWithTerminalRestoreOnPanic(int(os.Stdin.Fd()), oldState, func() { _, _ = io.Copy(ptmx, stdin) })
	_, _ = io.Copy(stdout, ptmx)

	return cmd.Wait()
}

func buildRsyncArgs(ignoreMatcher IgnoreMatcher, source, dest string) []string {
	args := []string{"rsync", "-a", "--delete", "--delete-excluded"}
	args = append(args, ignoreMatcher.toRsyncArgs()...)
	args = append(args, source, dest)
	slog.Debug("rsync args", "args", args)
	return args
}

func syncWorkspace(name, projectDir string) error {
	ignoreMatcher, err := readBubbleIgnore(projectDir)
	if err != nil {
		return err
	}

	homeOut, err := runShellExec(name, "sh", "-c", "echo $HOME")
	if err != nil {
		return subprocess.WrapExitError("Failed to resolve sandbox home directory", homeOut, err)
	}
	guestHome := strings.TrimSpace(string(homeOut))
	workspaceDest := guestHome + "/" + config.VMWorkspaceDir

	if out, err := runShellExec(name, "mkdir", "-p", workspaceDest); err != nil {
		return subprocess.WrapExitError("Failed to prepare sandbox workspace directory", out, err)
	}

	slog.Debug("syncing workspace", "projectDir", projectDir, "workspaceDest", workspaceDest)

	rsyncArgs := buildRsyncArgs(ignoreMatcher, projectDir+"/", workspaceDest+"/")

	if out, err := runShellExec(name, append([]string{"sudo"}, rsyncArgs...)...); err != nil {
		return subprocess.WrapExitError("Failed to sync project into sandbox", out, err)
	}

	cfg, cfgErr := newShellConfig(name)
	if cfgErr != nil {
		return cfgErr
	}
	uid, gid, err := readRunUserIDs(cfg)
	if err != nil {
		return err
	}
	if out, err := runShellExec(name, "sudo", "chown", "-R", uid+":"+gid, workspaceDest); err != nil {
		return subprocess.WrapExitError("Failed to set sandbox workspace ownership", out, err)
	}

	return nil
}

func ensureShellImage(name, dockerfilePath string) error {
	out, err := runShellExec(name, "sudo", "nerdctl", "image", "inspect", "bubble-agent")
	if err == nil {
		return nil
	}

	msg := strings.ToLower(string(out))
	if !strings.Contains(msg, "no such object") && !strings.Contains(msg, "no such image") && !strings.Contains(msg, "not found") {
		return subprocess.WrapExitError("Failed to check bubble-agent image", out, err)
	}

	cfg, cfgErr := newShellConfig(name)
	if cfgErr != nil {
		return cfgErr
	}
	cfg.DockerfilePath = dockerfilePath

	fmt.Fprintln(os.Stderr, "bubble: building sandbox image (this can take a few minutes on first run or after the image was removed; no output appears until it finishes)...")

	if buildErr := runBuildImage(name, cfg); buildErr != nil {
		return buildErr
	}

	fmt.Fprintln(os.Stderr, "bubble: sandbox image ready.")

	return nil
}

func EnterShell(name, projectDir, dockerfilePath string) error {
	if err := ensureShellImage(name, dockerfilePath); err != nil {
		return err
	}

	if err := syncWorkspace(name, projectDir); err != nil {
		return err
	}

	if err := runContainerShell(name, os.Stdin, os.Stdout, os.Stderr); err != nil {

		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return &subprocess.SilentExitError{Code: exitErr.ExitCode()}
		}

		if strings.HasPrefix(err.Error(), "bubble: error:") {
			return err
		}
		return subprocess.WrapExitError("Failed to enter container shell", nil, err)
	}
	return nil
}
