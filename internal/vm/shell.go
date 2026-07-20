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

// execCommand, termMakeRaw, and termRestore are package-level swappable vars
// following the same convention as runShellExec/runCopy in exec.go: each is
// initialized to the real stdlib/library function and overridden only in
// _test.go files, so runContainerShell's WR-01/WR-03 fixes are unit-testable
// without a real terminal or a real limactl binary.
var execCommand = exec.Command
var termMakeRaw = term.MakeRaw
var termRestore = term.Restore

// runWithTerminalRestoreOnPanic runs fn, and if fn panics, restores the host
// terminal to cooked mode (via termRestore, ignoring its own error) before
// re-raising the original panic value — ensuring a panic in a background
// goroutine never leaves the host terminal stuck in raw mode (WR-03). If fn
// returns normally, termRestore is not called by this helper; the happy-path
// restoration is the pre-existing defer registered once in runContainerShell.
func runWithTerminalRestoreOnPanic(fd int, oldState *term.State, fn func()) {
	defer func() {
		if r := recover(); r != nil {
			_ = termRestore(fd, oldState)
			panic(r)
		}
	}()
	fn()
}

// buildContainerRunArgs constructs the limactl/nerdctl argv, in a fixed,
// deterministic order, for entering the sandbox's interactive container
// shell. It is pure and side-effect-free: identical inputs always produce
// identical, order-stable output. No --name flag is ever included (CONT-01
// adjacency — repeated invocations never collide with a lingering
// container from an earlier, abnormally-terminated session). The
// credential mounts are three fixed, VM-local paths (created once by
// internal/vm/provision/setup.sh, never host-derived) bind-mounted
// read-write — a deliberate, contained reversal of D-06: /root/.claude and
// /root/.cursor (directories), plus /root/.claude.json (a FILE, sibling of
// /root/.claude, holding Claude Code's oauthAccount identity object).
// Mounting only the two directories (03-07's original architecture) left
// the identity file with no VM-native persistence path at all, which is
// exactly what G-03-21 diagnosed as the reason a second `bubble shell`
// session never recognized a first session's `claude login`. `claude
// login`/`cursor login` run inside a container session must be able to
// persist their result back into these VM-local paths for the *next*
// container spun from the same VM to see it; the reversal is contained
// because nothing mounted here ever traces back to a host file (see this
// plan's threat model). The workspace mount (vmWorkspacePath) is always
// read-write (D-09 — a disposable VM-local copy, never the host original).
func buildContainerRunArgs(name, vmWorkspacePath, runUser string) []string {
	fmt.Fprintf(os.Stderr, "bubble: info: entering sandbox shell (workspace=%s)\n", vmWorkspacePath)
	home := "/home/" + runUser
	return []string{
		"shell", name, "--",
		"sudo", "nerdctl", "run", "--rm", "-it",
		"--runtime", "runsc",
		// "--cap-drop=ALL",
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

// runContainerShell wraps the limactl/nerdctl subprocess chain with
// pty.Start (D-11), giving the container its own pty session distinct
// from the host tty — this ensures Ctrl+C only terminates the
// container's foreground process, never bubble itself (ROADMAP.md
// success criterion 5). The host terminal is switched to raw mode
// only after pty.Start succeeds, and is restored via a defer
// registered on the line immediately following that raw-mode call's
// success — covering the normal-return, error-return, and
// panic-during-io.Copy paths alike (D-12, Pitfall 3). SIGWINCH is
// forwarded into the pty via pty.InheritSize (D-13), including an
// initial synthetic resize sent before raw mode so the pty inherits
// the real terminal size from its very first frame.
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

// defaultSyncExcludes is the fixed SYNC-02 default exclude list, in this
// exact literal order (matches REQUIREMENTS.md's own ordering verbatim).
// syncWorkspace never mutates this slice in place — it is always copied
// before any project-specific .bubbleignore excludes are appended.
var defaultSyncExcludes = []string{"node_modules/", "__pycache__/", ".venv/", "venv/", "dist/", "build/", "target/", ".next/", "vendor/", "*.pyc"}

// readBubbleignore reads an optional, project-repo-controlled
// .bubbleignore file at the root of projectDir, following a
// .gitignore-style convention: blank lines and "#"-prefixed comment lines
// are skipped, and every other line is trimmed before being returned. A
// missing .bubbleignore file is not an error — it returns (nil, nil).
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

// buildRsyncArgs constructs the rsync argv as a pure []string — excludes
// are appended in slice order, unsorted and un-deduplicated, each as its
// own "--exclude" + value argv pair (never "--exclude=value") — so that
// untrusted .bubbleignore content can never be reinterpreted as a shell
// token (SYNC-03, Pitfall 2, T-03-07).
func buildRsyncArgs(excludes []string, source, dest string) []string {
	args := []string{"rsync", "-a", "--delete"}
	for _, e := range excludes {
		args = append(args, "--exclude", e)
	}
	args = append(args, source, dest)
	return args
}

// syncWorkspace rsyncs projectDir into the VM guest's disposable
// workspace copy (SYNC-01), applying defaultSyncExcludes plus any
// .bubbleignore entries (SYNC-02/SYNC-03), before any credential check or
// shell handoff. The guest's own $HOME (distinct from the host's home
// directory) is resolved via a fixed, non-interpolated probe script.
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
	// rsync runs via sudo (mirroring the post-rsync chown immediately below,
	// the same already-trusted guest-level sudo grant) because the
	// destination workspace directory may already be owned by the
	// container's non-root run-user from a previous session's post-rsync
	// chown — an unprivileged rsync can neither write into nor chgrp files
	// it no longer owns, which surfaces as "chgrp ... Operation not
	// permitted" on every `bubble shell` invocation after the first.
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
		// WR-02 (accepted risk): the *exec.ExitError below is
		// `limactl shell ... -- sudo nerdctl run ...`'s own process exit
		// code. Unlike the sentinel probe (see sentinelCheckScript's doc
		// comment in vm.go), there is no clean stdout-marker substitute for
		// disambiguating an *interactive* session's exit code — the
		// transport and the user's own in-container command share the same
		// exit-code channel. A rare transport-level failure (session drop,
		// VM disappearing mid-session) could in principle surface here and
		// be silently converted to a SilentExitError with no
		// "bubble: error:" line at all. This is accepted as a residual risk
		// of the interactive path: disambiguating further would require
		// parsing limactl's own stderr for known session-failure text,
		// which is brittle across limactl versions.
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return &subprocess.SilentExitError{Code: exitErr.ExitCode()}
		}
		// WR-03: runContainerShell's own internal failure paths (e.g.
		// "Failed to resolve sandbox home directory") already return fully
		// formatted, "bubble: error: "-prefixed errors. Re-wrapping an
		// already-prefixed error through WrapExitError here would produce a
		// doubled "bubble: error: ... bubble: error: ..." message, so pass
		// it straight through unmodified instead.
		if strings.HasPrefix(err.Error(), "bubble: error:") {
			return err
		}
		return subprocess.WrapExitError("Failed to enter container shell", nil, err)
	}
	return nil
}
