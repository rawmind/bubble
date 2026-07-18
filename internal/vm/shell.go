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
// credential mounts (vmClaudePath, vmCursorPath) are always read-only
// (:ro, D-06); the workspace mount (vmWorkspacePath) is always read-write
// (D-09 — a disposable VM-local copy, never the host original).
func buildContainerRunArgs(name, vmClaudePath, vmCursorPath, vmWorkspacePath, vmClaudeJSONPath string) []string {
	args := []string{
		"shell", name, "--",
		"sudo", "nerdctl", "run", "--rm", "-it",
		"--runtime", "runsc",
		"-v", vmClaudePath + ":/root/.claude:ro",
		"-v", vmCursorPath + ":/root/.cursor:ro",
	}
	if vmClaudeJSONPath != "" {
		args = append(args, "-v", vmClaudeJSONPath+":/root/.claude.json:ro")
	}
	args = append(args,
		"-v", vmWorkspacePath+":/bubble",
		"-w", "/bubble",
		"bubble-agent",
		"bash", "-l",
	)
	return args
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
var runContainerShell = func(name, vmClaudeJSONPath string, stdin io.Reader, stdout, stderr io.Writer) error {
	hostHomeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("bubble: error: could not resolve home directory: %w", err)
	}

	homeOut, err := runShellExec(name, "sh", "-c", "echo $HOME")
	if err != nil {
		return subprocess.WrapExitError("Failed to resolve sandbox home directory", homeOut, err)
	}
	guestHome := strings.TrimSpace(string(homeOut))
	vmWorkspacePath := guestHome + "/" + config.VMWorkspaceDir

	args := buildContainerRunArgs(name, filepath.Join(hostHomeDir, ".claude"), filepath.Join(hostHomeDir, ".cursor"), vmWorkspacePath, vmClaudeJSONPath)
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
	if out, err := runShellExec(name, rsyncArgs...); err != nil {
		return subprocess.WrapExitError("Failed to sync project into sandbox", out, err)
	}

	return nil
}

// syncClaudeAuthFile copies a present host ~/.claude.json (Claude Code's
// OAuth/account state, a FILE that sits directly under $HOME as a sibling
// of ~/.claude/ — never inside it, per the debug session's root-cause
// analysis in .planning/debug/credentials-not-visible-in-container.md) into
// the VM guest's own $HOME on every bubble shell invocation (G-03-17). A
// host with no ~/.claude.json is not an error — it is the common case for
// hosts that never authenticated Claude Code, or only use Cursor Agent —
// and returns ("", nil) without ever calling runCopy; it does, however,
// best-effort remove any stale guest-side copy left by an earlier session
// in that case (CR-02), so a revoked/rotated host token never persists on
// the VM disk after the host's own copy is gone. Lima's own mounts: block
// only accepts directory locations, so this file cannot be live-mounted
// the same way ~/.claude and ~/.cursor are; it is instead copied via the
// existing limactl-copy-backed runCopy var (already used by buildImage's
// Dockerfile staging) into the guest's own $HOME — proven writable by the
// non-root guest login user without sudo, unlike a host-path-mirrored
// location. The destination is pre-locked to 0600 before the copy lands
// (WR-01) and chmod'd 0600 again immediately after, since limactl copy
// does not guarantee preserving the host file's restrictive permission
// bits and this file carries a live OAuth token (T-03-17).
func syncClaudeAuthFile(name string) (string, error) {
	hostHomeDir, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("bubble: error: could not resolve home directory: %w", err)
	}

	hostClaudeJSON := filepath.Join(hostHomeDir, ".claude.json")
	if _, statErr := os.Stat(hostClaudeJSON); statErr != nil {
		if os.IsNotExist(statErr) {
			// Best-effort cleanup of any stale guest-side copy from an
			// earlier session (CR-02). A bubble VM is resumed, not
			// recreated, across invocations, so a guest-side copy written
			// by an earlier session survives on the VM's persistent disk
			// even after the host file is deleted/rotated (e.g. `claude
			// logout`). Without this, a revoked/rotated OAuth token would
			// remain readable on the guest disk indefinitely. Failure to
			// clean up is deliberately non-fatal here — it must never
			// block a shell session for a host that has no auth file at
			// all (the common case for hosts that never authenticated
			// Claude Code).
			if homeOut, homeErr := runShellExec(name, "sh", "-c", "echo $HOME"); homeErr == nil {
				guestHome := strings.TrimSpace(string(homeOut))
				_, _ = runShellExec(name, "rm", "-f", guestHome+"/"+config.VMClaudeAuthFile)
			}
			return "", nil
		}
		return "", fmt.Errorf("bubble: error: could not check ~/.claude.json: %w", statErr)
	}

	homeOut, err := runShellExec(name, "sh", "-c", "echo $HOME")
	if err != nil {
		return "", subprocess.WrapExitError("Failed to resolve sandbox home directory", homeOut, err)
	}
	guestHome := strings.TrimSpace(string(homeOut))
	guestClaudeJSON := guestHome + "/" + config.VMClaudeAuthFile

	// Pre-lock the destination's permissions before any content lands in
	// it (WR-01): limactl copy does not guarantee preserving the host
	// file's restrictive permission bits, so without this the freshly
	// written OAuth-bearing file could sit briefly at a guest-default
	// (e.g. umask-derived, more permissive) mode between the copy landing
	// and the chmod below. This narrows, but per limactl's undocumented
	// copy-destination semantics cannot fully guarantee elimination of,
	// that window — the chmod immediately after copy remains as a
	// defense-in-depth second lock-down.
	if out, err := runShellExec(name, "install", "-m", "0600", "/dev/null", guestClaudeJSON); err != nil {
		return "", subprocess.WrapExitError("Failed to pre-lock sandboxed ~/.claude.json copy destination", out, err)
	}

	if out, err := runCopy(hostClaudeJSON, name+":"+guestClaudeJSON); err != nil {
		return "", subprocess.WrapExitError("Failed to copy ~/.claude.json into sandbox", out, err)
	}

	if out, err := runShellExec(name, "chmod", "0600", guestClaudeJSON); err != nil {
		return "", subprocess.WrapExitError("Failed to set permissions on sandboxed ~/.claude.json copy", out, err)
	}

	return guestClaudeJSON, nil
}

// credentialProbeScript is the fixed, non-interpolated literal run inside a
// throwaway container to test whether the mounted host credential
// directories are actually readable from inside the sandbox (D-07). It is
// a functional probe executed in the real container/VM context, per
// RESEARCH.md's "Don't Hand-Roll" guidance — /root/.claude and
// /root/.cursor would not exist when probing the raw VM guest filesystem
// directly.
const credentialProbeScript = `test -r /root/.claude && echo claude-readable || echo claude-unreadable; test -r /root/.cursor && echo cursor-readable || echo cursor-unreadable`

// claudeJSONProbeScript is a semicolon-prefixed continuation of
// credentialProbeScript, appended only when a vmClaudeJSONPath is present
// for the session — closing the exact blind spot G-03-17's debug session
// found (the probe previously only checked the ~/.claude DIRECTORY, which
// is always readable regardless of whether the sibling ~/.claude.json file
// was ever mounted at all).
const claudeJSONProbeScript = `; test -r /root/.claude.json && echo claude-json-readable || echo claude-json-unreadable`

// checkCredentialReadable runs a single throwaway, non-interactive
// container to confirm both mounted host credential directories
// (~/.claude, ~/.cursor) are readable inside the sandbox before raw mode
// is ever entered. Unreadable directories accumulate hand-authored,
// path-specific errors (never routed through subprocess.WrapExitError's
// generic stderr passthrough) so the user gets an actionable remediation
// hint instead of a confusing empty credential directory inside the
// container (D-07, CONT-02, CONT-03).
func checkCredentialReadable(name, vmClaudeJSONPath string) error {
	hostHomeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("bubble: error: could not resolve home directory: %w", err)
	}

	vmClaudePath := filepath.Join(hostHomeDir, ".claude")
	vmCursorPath := filepath.Join(hostHomeDir, ".cursor")

	args := []string{
		"sudo", "nerdctl", "run", "--rm",
		"--runtime", "runsc",
		"-v", vmClaudePath + ":/root/.claude:ro",
		"-v", vmCursorPath + ":/root/.cursor:ro",
	}
	script := credentialProbeScript
	if vmClaudeJSONPath != "" {
		args = append(args, "-v", vmClaudeJSONPath+":/root/.claude.json:ro")
		script += claudeJSONProbeScript
	}
	args = append(args, "bubble-agent", "sh", "-c", script)

	out, err := runShellExec(name, args...)
	if err != nil {
		return subprocess.WrapExitError("Failed to check credential readability", out, err)
	}

	output := string(out)
	var errs []error
	if strings.Contains(output, "claude-unreadable") {
		errs = append(errs, errors.New("bubble: error: ~/.claude is not readable inside the sandbox — check host file permissions (`ls -la ~/.claude`) and re-run bubble shell"))
	}
	if strings.Contains(output, "cursor-unreadable") {
		errs = append(errs, errors.New("bubble: error: ~/.cursor is not readable inside the sandbox — check host file permissions (`ls -la ~/.cursor`) and re-run bubble shell"))
	}
	if strings.Contains(output, "claude-json-unreadable") {
		errs = append(errs, errors.New("bubble: error: ~/.claude.json is not readable inside the sandbox — check host file permissions (`ls -la ~/.claude.json`) and re-run bubble shell"))
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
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

	vmClaudeJSONPath, err := syncClaudeAuthFile(name)
	if err != nil {
		return err
	}

	if err := checkCredentialReadable(name, vmClaudeJSONPath); err != nil {
		return err
	}

	if err := runContainerShell(name, vmClaudeJSONPath, os.Stdin, os.Stdout, os.Stderr); err != nil {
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
