package vm

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"bubble/internal/config"
	"bubble/internal/subprocess"
)

var newShellConfig = config.New
var runBuildImage = buildImage

var runContainerShell = func(name string, stdin io.Reader, stdout, stderr io.Writer) error {
	args := []string{
		"shell", name, "--",
		"sudo", "nerdctl", "run", "--rm", "-it",
		"--runtime", "runsc",
		"bubble-agent",
		"bash", "-l",
	}

	cmd := exec.Command("limactl", args...)
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	return cmd.Run()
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
		return subprocess.WrapExitError("Failed to resolve sandbox home directory", err)
	}
	guestHome := strings.TrimSpace(string(homeOut))

	workspaceDest := guestHome + "/" + config.VMWorkspaceDir

	if _, err := runShellExec(name, "mkdir", "-p", workspaceDest); err != nil {
		return subprocess.WrapExitError("Failed to prepare sandbox workspace directory", err)
	}

	fmt.Fprintln(os.Stdout, "bubble: info: syncing project into sandbox...")

	excludes := append(append([]string{}, defaultSyncExcludes...), extra...)
	rsyncArgs := buildRsyncArgs(excludes, projectDir+"/", workspaceDest+"/")
	if _, err := runShellExec(name, rsyncArgs...); err != nil {
		return subprocess.WrapExitError("Failed to sync project into sandbox", err)
	}

	return nil
}

// credentialProbeScript is the fixed, non-interpolated literal run inside a
// throwaway container to test whether the mounted host credential
// directories are actually readable from inside the sandbox (D-07). It is
// a functional probe executed in the real container/VM context, per
// RESEARCH.md's "Don't Hand-Roll" guidance — /root/.claude and
// /root/.cursor would not exist when probing the raw VM guest filesystem
// directly.
const credentialProbeScript = `test -r /root/.claude && echo claude-readable || echo claude-unreadable; test -r /root/.cursor && echo cursor-readable || echo cursor-unreadable`

// checkCredentialReadable runs a single throwaway, non-interactive
// container to confirm both mounted host credential directories
// (~/.claude, ~/.cursor) are readable inside the sandbox before raw mode
// is ever entered. Unreadable directories accumulate hand-authored,
// path-specific errors (never routed through subprocess.WrapExitError's
// generic stderr passthrough) so the user gets an actionable remediation
// hint instead of a confusing empty credential directory inside the
// container (D-07, CONT-02, CONT-03).
func checkCredentialReadable(name string) error {
	hostHomeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("bubble: error: could not resolve home directory: %w", err)
	}

	vmClaudePath := filepath.Join(hostHomeDir, ".claude")
	vmCursorPath := filepath.Join(hostHomeDir, ".cursor")

	out, err := runShellExec(name,
		"sudo", "nerdctl", "run", "--rm",
		"--runtime", "runsc",
		"-v", vmClaudePath+":/root/.claude:ro",
		"-v", vmCursorPath+":/root/.cursor:ro",
		"bubble-agent",
		"sh", "-c", credentialProbeScript,
	)
	if err != nil {
		return subprocess.WrapExitError("Failed to check credential readability", err)
	}

	output := string(out)
	var errs []error
	if strings.Contains(output, "claude-unreadable") {
		errs = append(errs, errors.New("bubble: error: ~/.claude is not readable inside the sandbox — check host file permissions (`ls -la ~/.claude`) and re-run bubble shell"))
	}
	if strings.Contains(output, "cursor-unreadable") {
		errs = append(errs, errors.New("bubble: error: ~/.cursor is not readable inside the sandbox — check host file permissions (`ls -la ~/.cursor`) and re-run bubble shell"))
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
		return subprocess.WrapExitError("Failed to check bubble-agent image", err)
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

	if err := checkCredentialReadable(name); err != nil {
		return err
	}

	if err := runContainerShell(name, os.Stdin, os.Stdout, os.Stderr); err != nil {
		return subprocess.WrapExitError("Failed to enter container shell", err)
	}
	return nil
}
