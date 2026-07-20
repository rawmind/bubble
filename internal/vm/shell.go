package vm

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/creack/pty"
	"golang.org/x/term"

	"bubble/internal/config"
	"bubble/internal/subprocess"
)

var newShellConfig = config.New
var runBuildImage = buildImage

var execCommand = exec.Command
var termMakeRaw = term.MakeRaw
var termRestore = term.Restore

func runWithTerminalRestoreOnPanic(fd int, oldState *term.State, fn func()) {
	defer func() {
		if r := recover(); r != nil {
			_ = termRestore(fd, oldState)
			panic(r)
		}
	}()
	fn()
}

func buildContainerRunArgs(name, vmWorkspacePath, runUser string) []string {
	fmt.Fprintf(os.Stderr, "bubble: info: entering sandbox shell (workspace=%s)\n", vmWorkspacePath)
	home := "/home/" + runUser
	return []string{
		"shell", name, "--",
		"sudo", "nerdctl", "run", "--rm", "-it",
		"--runtime", "runsc",
		"--security-opt=no-new-privileges",
		"--user", runUser,
		"-v", home + "/.claude:" + home + "/.claude",
		"-v", home + "/.cursor:" + home + "/.cursor",
		"-v", home + "/.claude.json:" + home + "/.claude.json",
		"-v", vmWorkspacePath + ":" + home + "/bubble",
		"-w", home + "/bubble",
		"bubble-agent",
		"bash", "-l",
	}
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

	args := buildContainerRunArgs(name, vmWorkspacePath, cfg.ContainerdUser)
	cmd := execCommand("limactl", args...)

	ptmx, err := pty.Start(cmd)
	if err != nil {
		return err
	}
	defer func() { _ = ptmx.Close() }()

	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	winch <- syscall.SIGWINCH
	defer func() { signal.Stop(winch); close(winch) }()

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

var defaultSyncExcludes = []string{"node_modules/", "__pycache__/", ".venv/", "venv/", "dist/", "build/", "target/", ".next/", "vendor/", "*.pyc"}

func readBubbleignore(projectDir string) ([]string, error) {
	data, err := os.ReadFile(filepath.Join(projectDir, ".bubbleignore"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("bubble: error: could not read .bubbleignore: %w", err)
	}

	var lines []string
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		lines = append(lines, trimmed)
	}
	return lines, nil
}

func buildRsyncArgs(excludes []string, source, dest string) []string {
	args := []string{"rsync", "-a", "--delete"}
	for _, e := range excludes {
		args = append(args, "--exclude", e)
	}
	args = append(args, source, dest)
	return args
}

func syncWorkspace(name, projectDir string) error {
	extra, err := readBubbleignore(projectDir)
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

	fmt.Fprintln(os.Stdout, "bubble: info: syncing project into sandbox...")

	excludes := append(append([]string{}, defaultSyncExcludes...), extra...)
	rsyncArgs := buildRsyncArgs(excludes, projectDir+"/", workspaceDest+"/")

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

func ensureShellImage(name string) error {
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

	if buildErr := runBuildImage(name, cfg); buildErr != nil {
		return buildErr
	}

	return nil
}

func EnterShell(name, projectDir string) error {
	if err := ensureShellImage(name); err != nil {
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
