package vm

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
)

// TestBuildExportContainerArgs_NeverIncludesInteractiveTTYFlag proves the
// export container run never includes the "-it" interactive-TTY flag
// buildContainerRunArgs uses for the interactive `bubble shell` path (D-00
// — this container run is fully non-interactive).
func TestBuildExportContainerArgs_NeverIncludesInteractiveTTYFlag(t *testing.T) {
	args := buildExportContainerArgs("/home/wanderer/workspace", "/home/wanderer/output", "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", "wanderer")

	for _, a := range args {
		require.NotEqual(t, "-it", a)
	}
}

// TestBuildExportContainerArgs_NeverIncludesCredentialMounts proves the
// export container run mounts none of buildContainerRunArgs's three
// credential bind-mount pairs — git diff needs no Claude Code credentials.
func TestBuildExportContainerArgs_NeverIncludesCredentialMounts(t *testing.T) {
	args := buildExportContainerArgs("/home/wanderer/workspace", "/home/wanderer/output", "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", "wanderer")

	forbidden := []string{
		"/root/.claude:/root/.claude",
		"/root/.cursor:/root/.cursor",
		"/root/.claude.json:/root/.claude.json",
	}
	for _, f := range forbidden {
		for _, a := range args {
			require.NotEqual(t, f, a)
		}
	}
}

// TestBuildExportContainerArgs_ContainsExpectedElements proves the argv
// contains the -e HOST_HEAD, -v workspace, -v output, and bubble-agent
// elements in the documented adjacency, and that the trailing script
// contains the required substrings.
func TestBuildExportContainerArgs_ContainsExpectedElements(t *testing.T) {
	hostHEAD := "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
	args := buildExportContainerArgs("/guest/workspace", "/guest/output", hostHEAD, "wanderer")

	require.Contains(t, args, "bubble-agent")

	found := false
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "-e" && args[i+1] == "HOST_HEAD="+hostHEAD {
			found = true
		}
	}
	require.True(t, found, "expected -e immediately followed by HOST_HEAD=<value>")

	found = false
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "-v" && args[i+1] == "/guest/workspace:/home/wanderer/bubble" {
			found = true
		}
	}
	require.True(t, found, "expected -v immediately followed by /guest/workspace:/home/wanderer/bubble")

	found = false
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "-v" && args[i+1] == "/guest/output:/export" {
			found = true
		}
	}
	require.True(t, found, "expected -v immediately followed by /guest/output:/export")

	found = false
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "-w" && args[i+1] == "/home/wanderer/bubble" {
			found = true
		}
	}
	require.True(t, found, "expected -w immediately followed by /home/wanderer/bubble")

	require.GreaterOrEqual(t, len(args), 3)
	require.Equal(t, []string{"sh", "-c"}, args[len(args)-3:len(args)-1])

	script := args[len(args)-1]
	require.Contains(t, script, "git diff --binary \"$HOST_HEAD\"")
	require.Contains(t, script, "git merge-base --is-ancestor \"$HOST_HEAD\" HEAD")
	require.Contains(t, script, headMismatchMarker)
	require.Contains(t, script, "git ls-files --others --exclude-standard")
	require.Contains(t, script, "rm -f /export/changes.patch")

	// The rm -f must sit strictly between the HEAD-mismatch guard's "fi"
	// and the git diff write — never before the guard (which would delete
	// a pre-existing patch file even when the export is about to fail on
	// divergence) and always before the write it exists to unblock.
	guardEndIdx := strings.Index(script, "fi\n")
	rmIdx := strings.Index(script, "rm -f /export/changes.patch")
	writeIdx := strings.Index(script, "git diff --binary \"$HOST_HEAD\" > /export/changes.patch")
	require.Greater(t, rmIdx, guardEndIdx, "rm -f must come after the HEAD-mismatch guard's exit path, never before it")
	require.Less(t, rmIdx, writeIdx, "rm -f must come before the git diff write it exists to unblock")
}

// TestBuildExportContainerArgs_ScriptNeverContainsLiteralHostHEAD proves
// hostHEAD flows into the container exclusively via the -e argv element —
// the embedded script text itself never contains the literal hostHEAD
// value, only the $HOST_HEAD shell variable reference (Pattern 2, T-04-04).
func TestBuildExportContainerArgs_ScriptNeverContainsLiteralHostHEAD(t *testing.T) {
	hostHEAD := "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
	args := buildExportContainerArgs("/guest/workspace", "/guest/output", hostHEAD, "wanderer")

	script := args[len(args)-1]
	require.NotContains(t, script, hostHEAD)
}

// TestBuildExportContainerArgs_UserAndMountsUseRunUserParam proves the
// --user, -v workspace-mount, and -w literals are all genuinely sourced
// from the runUser parameter (never hardcoded to "root"/"/bubble") by
// asserting the produced argv against two distinct runUser values and
// confirming the literals differ accordingly (D-09/D-10, T-04.1-02).
func TestBuildExportContainerArgs_UserAndMountsUseRunUserParam(t *testing.T) {
	hostHEAD := "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"

	wandererArgs := buildExportContainerArgs("/home/wanderer/workspace", "/home/wanderer/output", hostHEAD, "wanderer")
	otherArgs := buildExportContainerArgs("/home/otheruser/workspace", "/home/otheruser/output", hostHEAD, "otheruser")

	for _, args := range []struct {
		name string
		args []string
		user string
	}{
		{"wanderer", wandererArgs, "wanderer"},
		{"otheruser", otherArgs, "otheruser"},
	} {
		t.Run(args.name, func(t *testing.T) {
			found := false
			for i := 0; i < len(args.args)-1; i++ {
				if args.args[i] == "--user" && args.args[i+1] == args.user {
					found = true
				}
			}
			require.True(t, found, "expected --user immediately followed by %q", args.user)
			require.NotContains(t, args.args, "root", "argv must never contain the hardcoded literal \"root\"")

			wantMount := "/home/" + args.user + "/workspace:/home/" + args.user + "/bubble"
			require.Contains(t, args.args, wantMount)
			for _, a := range args.args {
				require.NotEqual(t, "/home/"+args.user+"/workspace:/bubble", a, "argv must never contain the old un-relocated /bubble literal")
			}

			found = false
			for i := 0; i < len(args.args)-1; i++ {
				if args.args[i] == "-w" && args.args[i+1] == "/home/"+args.user+"/bubble" {
					found = true
				}
			}
			require.True(t, found, "expected -w immediately followed by /home/%s/bubble", args.user)
		})
	}

	// Proves the literals genuinely differ between the two runUser values —
	// not coincidentally identical due to a hardcoded fallback.
	require.NotEqual(t, wandererArgs, otherArgs)
}

// TestValidateHostHEAD covers the accept/reject cases for a plain-ASCII-hex
// string equality check against git's own SHA-1/SHA-256 hex output shape.
func TestValidateHostHEAD(t *testing.T) {
	sha1 := "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
	sha256 := "deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef"

	cases := []struct {
		name    string
		head    string
		wantErr bool
	}{
		{"valid 40-char lowercase hex (SHA-1)", sha1, false},
		{"valid 64-char lowercase hex (SHA-256)", sha256, false},
		{"empty string", "", true},
		{"39-char hex string", sha1[:39], true},
		{"41-char hex string", sha1 + "a", true},
		{"contains uppercase hex digit", "Deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", true},
		{"contains non-hex character", "zeadbeefdeadbeefdeadbeefdeadbeefdeadbeef", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateHostHEAD(tc.head)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// restoreExportHostGitVars snapshots every overridable var this file's
// host-git-facing tests touch, restoring them via t.Cleanup.
func restoreExportHostGitVars(t *testing.T) {
	t.Helper()
	origRevParse := runHostGitRevParse
	origLookup := lookupHostGit
	t.Cleanup(func() {
		runHostGitRevParse, lookupHostGit = origRevParse, origLookup
	})
}

func TestHostGitHEAD_SuccessTrimsOutput(t *testing.T) {
	restoreExportHostGitVars(t)

	sha := "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte(sha + "\n"), nil
	}

	head, err := hostGitHEAD("/some/project")
	require.NoError(t, err)
	require.Equal(t, sha, head)
}

func TestHostGitHEAD_ErrorIsWrapped(t *testing.T) {
	restoreExportHostGitVars(t)

	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte("fatal: not a git repository"), errors.New("exit status 128")
	}

	_, err := hostGitHEAD("/some/project")
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to resolve host git HEAD")
}

func TestHostGitHEAD_UnexpectedOutputReturnsError(t *testing.T) {
	restoreExportHostGitVars(t)

	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte("not-a-sha\n"), nil
	}

	_, err := hostGitHEAD("/some/project")
	require.Error(t, err)
	require.Contains(t, err.Error(), "unexpected")
}

func TestCheckHostGitAvailable_NotFoundReturnsError(t *testing.T) {
	restoreExportHostGitVars(t)

	lookupHostGit = func(file string) (string, error) {
		return "", errors.New("exec: \"git\": executable file not found in $PATH")
	}

	err := checkHostGitAvailable()
	require.Error(t, err)
	require.Contains(t, err.Error(), "git not found on PATH")
}

func TestCheckHostGitAvailable_FoundReturnsNil(t *testing.T) {
	restoreExportHostGitVars(t)

	lookupHostGit = func(file string) (string, error) {
		return "/usr/bin/git", nil
	}

	require.NoError(t, checkHostGitAvailable())
}

// exportTestConfig returns a real, temp-dir-backed config.Config with its
// OutputDir already created, for ExportChanges tests.
func exportTestConfig(t *testing.T) config.Config {
	t.Helper()
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	cfg, err := config.New("bubble-exporttest-0000000000000000")
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(cfg.OutputDir(), 0o755))
	return cfg
}

// restoreExportChangesVars snapshots every overridable package-level var
// ExportChanges touches, restoring them via t.Cleanup, following
// vm_test.go's restoreEnsureVars convention.
func restoreExportChangesVars(t *testing.T) {
	t.Helper()
	origLookup := lookupHostGit
	origRevParse := runHostGitRevParse
	origEnsureExisting := ensureExistingVM
	origShellExec := runShellExec
	origNewShellConfig := newShellConfig
	origRunBuildImage := runBuildImage
	t.Cleanup(func() {
		lookupHostGit = origLookup
		runHostGitRevParse = origRevParse
		ensureExistingVM = origEnsureExisting
		runShellExec = origShellExec
		newShellConfig = origNewShellConfig
		runBuildImage = origRunBuildImage
	})
}

// newRoutingShellExec returns a fake runShellExec that recognizes this
// file's three call shapes (ensureShellImage's image-inspect probe,
// resolveGuestHome's $HOME probe, and the export container run itself) and
// routes the export container run to (exportOut, exportErr). Every call's
// args are appended to *calls for later inspection (e.g. proving rsync is
// never invoked).
func newRoutingShellExec(exportOut []byte, exportErr error, calls *[][]string) func(name string, args ...string) ([]byte, error) {
	return func(name string, args ...string) ([]byte, error) {
		*calls = append(*calls, append([]string{}, args...))
		switch {
		case len(args) >= 3 && args[0] == "sudo" && args[1] == "nerdctl" && args[2] == "image":
			return nil, nil
		case len(args) == 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME":
			return []byte("/home/wanderer\n"), nil
		case len(args) >= 3 && args[0] == "sudo" && args[1] == "nerdctl" && args[2] == "run":
			return exportOut, exportErr
		default:
			return nil, fmt.Errorf("unexpected runShellExec call: %v", args)
		}
	}
}

// captureOutput redirects os.Stdout/os.Stderr for the duration of fn,
// returning what was written to each as strings.
func captureOutput(t *testing.T, fn func()) (stdout, stderr string) {
	t.Helper()
	origOut, origErr := os.Stdout, os.Stderr
	rOut, wOut, err := os.Pipe()
	require.NoError(t, err)
	rErr, wErr, err := os.Pipe()
	require.NoError(t, err)
	os.Stdout, os.Stderr = wOut, wErr
	defer func() { os.Stdout, os.Stderr = origOut, origErr }()

	fn()

	require.NoError(t, wOut.Close())
	require.NoError(t, wErr.Close())
	outBytes, _ := io.ReadAll(rOut)
	errBytes, _ := io.ReadAll(rErr)
	return string(outBytes), string(errBytes)
}

// TestExportChanges_HostGitUnavailableReturnsImmediately covers: a failed
// checkHostGitAvailable (simulated via lookupHostGit) returns immediately,
// never calling ensureExistingVM, hostGitHEAD (runHostGitRevParse), or
// runShellExec (which backs ensureShellImage/resolveGuestHome/the export
// container run).
func TestExportChanges_HostGitUnavailableReturnsImmediately(t *testing.T) {
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)

	lookupHostGit = func(file string) (string, error) { return "", errors.New("not found") }

	ensureExistingCalls := 0
	ensureExistingVM = func(name string, cfg config.Config) error { ensureExistingCalls++; return nil }

	shellExecCalls := 0
	runShellExec = func(name string, args ...string) ([]byte, error) { shellExecCalls++; return nil, nil }

	revParseCalls := 0
	runHostGitRevParse = func(projectDir string) ([]byte, error) { revParseCalls++; return nil, nil }

	err := ExportChanges("sandbox", cfg, "/some/project")
	require.Error(t, err)
	require.Contains(t, err.Error(), "git not found on PATH")
	require.Equal(t, 0, ensureExistingCalls)
	require.Equal(t, 0, shellExecCalls)
	require.Equal(t, 0, revParseCalls)
}

// TestExportChanges_EnsureExistingFailureReturnsImmediately covers: a
// failed ensureExistingVM returns that error immediately, never calling
// hostGitHEAD (runHostGitRevParse) or runShellExec (which backs
// ensureShellImage/resolveGuestHome/the export container run).
func TestExportChanges_EnsureExistingFailureReturnsImmediately(t *testing.T) {
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)

	lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }

	wantErr := errors.New("bubble: error: no sandbox found for this project")
	ensureExistingVM = func(name string, cfg config.Config) error { return wantErr }

	shellExecCalls := 0
	runShellExec = func(name string, args ...string) ([]byte, error) { shellExecCalls++; return nil, nil }
	revParseCalls := 0
	runHostGitRevParse = func(projectDir string) ([]byte, error) { revParseCalls++; return nil, nil }

	err := ExportChanges("sandbox", cfg, "/some/project")
	require.ErrorIs(t, err, wantErr)
	require.Equal(t, 0, shellExecCalls)
	require.Equal(t, 0, revParseCalls)
}

// TestExportChanges_HeadMismatchNeverWritesPatchFile covers D-03: a
// HEAD-mismatch marker in runShellExec's captured output (plus a non-nil
// error) produces a "bubble: error:" prefixed error mentioning the
// mismatch and instructing the user to re-run `bubble shell`, and never
// writes/truncates/deletes the pre-existing patch file.
func TestExportChanges_HeadMismatchNeverWritesPatchFile(t *testing.T) {
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)

	lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }
	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
	}
	ensureExistingVM = func(name string, cfg config.Config) error { return nil }

	preSeeded := []byte("pre-existing patch content")
	require.NoError(t, os.WriteFile(cfg.PatchFilePath(), preSeeded, 0o644))

	mismatchOut := []byte(headMismatchMarker + ": container=aaaa host=bbbb")
	var calls [][]string
	runShellExec = newRoutingShellExec(mismatchOut, errors.New("exit status 17"), &calls)

	err := ExportChanges("sandbox", cfg, "/some/project")
	require.Error(t, err)
	require.Contains(t, err.Error(), "bubble: error:")
	require.Contains(t, err.Error(), "diverged")
	require.Contains(t, err.Error(), "bubble shell")

	after, readErr := os.ReadFile(cfg.PatchFilePath())
	require.NoError(t, readErr)
	require.Equal(t, preSeeded, after, "HEAD mismatch must never write/truncate/delete a pre-existing patch file")
}

// TestExportChanges_GenericRunShellExecFailureWrapped covers: a
// runShellExec failure whose output does NOT contain the HEAD-mismatch
// marker is wrapped via subprocess.WrapExitError with context "Failed to
// export changes".
func TestExportChanges_GenericRunShellExecFailureWrapped(t *testing.T) {
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)

	lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }
	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
	}
	ensureExistingVM = func(name string, cfg config.Config) error { return nil }

	var calls [][]string
	runShellExec = newRoutingShellExec([]byte("some unrelated failure"), errors.New("exit status 1"), &calls)

	err := ExportChanges("sandbox", cfg, "/some/project")
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to export changes")
}

// TestExportChanges_SuccessWithUntrackedFilesPrintsWarning covers D-01: a
// successful export whose captured output lists untracked file paths
// prints a warning mentioning every path and returns nil.
func TestExportChanges_SuccessWithUntrackedFilesPrintsWarning(t *testing.T) {
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)

	lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }
	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
	}
	ensureExistingVM = func(name string, cfg config.Config) error { return nil }

	require.NoError(t, os.WriteFile(cfg.PatchFilePath(), []byte("diff --git a/foo b/foo\n"), 0o644))

	untrackedOut := []byte("path/one.txt\npath/two.txt\n")
	var calls [][]string
	runShellExec = newRoutingShellExec(untrackedOut, nil, &calls)

	var callErr error
	_, stderr := captureOutput(t, func() {
		callErr = ExportChanges("sandbox", cfg, "/some/project")
	})

	require.NoError(t, callErr)
	require.Contains(t, stderr, "path/one.txt")
	require.Contains(t, stderr, "path/two.txt")
}

// TestExportChanges_EmptyDiffPrintsNoChangesMessage covers ROADMAP.md
// success criterion 3: an empty diff still writes a 0-byte patch file and
// prints a clear, non-error "no changes" message, returning nil.
func TestExportChanges_EmptyDiffPrintsNoChangesMessage(t *testing.T) {
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)

	lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }
	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
	}
	ensureExistingVM = func(name string, cfg config.Config) error { return nil }

	require.NoError(t, os.WriteFile(cfg.PatchFilePath(), []byte{}, 0o644))

	var calls [][]string
	runShellExec = newRoutingShellExec([]byte(""), nil, &calls)

	var callErr error
	stdout, _ := captureOutput(t, func() {
		callErr = ExportChanges("sandbox", cfg, "/some/project")
	})

	require.NoError(t, callErr)
	require.Contains(t, stdout, "no changes")
}

// TestExportChanges_NeverInvokesRsync drives the full happy path (all
// dependencies overridden to succeed) and asserts none of the captured
// runShellExec call argument slices contain "rsync" anywhere — proving
// syncWorkspace's rsync path (D-00) is never reached by ExportChanges.
func TestExportChanges_NeverInvokesRsync(t *testing.T) {
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)

	lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }
	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
	}
	ensureExistingVM = func(name string, cfg config.Config) error { return nil }

	require.NoError(t, os.WriteFile(cfg.PatchFilePath(), []byte("diff --git a/foo b/foo\n"), 0o644))

	var calls [][]string
	runShellExec = newRoutingShellExec([]byte(""), nil, &calls)

	err := ExportChanges("sandbox", cfg, "/some/project")
	require.NoError(t, err)

	for _, c := range calls {
		for _, a := range c {
			require.NotContains(t, a, "rsync")
		}
	}
}

// runGit is a small test helper running `git <args...>` in dir, failing the
// test on error with combined output attached for diagnosis.
func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=bubble-test", "GIT_AUTHOR_EMAIL=bubble-test@example.com",
		"GIT_COMMITTER_NAME=bubble-test", "GIT_COMMITTER_EMAIL=bubble-test@example.com",
	)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v failed: %s", args, string(out))
	return strings.TrimSpace(string(out))
}

// TestExportGuardLogic_CommitAheadOfUnmovedHostSucceeds proves the fixed
// guard/diff commands buildExportContainerArgs embeds — "git merge-base
// --is-ancestor \"$HOST_HEAD\" HEAD" then "git diff --binary
// \"$HOST_HEAD\"" — against a REAL git repository (no container/VM
// required, since this is plain git semantics): committing inside the
// sandbox while the host HEAD stays put must NOT trip the guard, and the
// resulting patch must contain the sandbox-only commit's content. This is
// the exact scenario from the reported bug (commit inside `bubble shell`,
// then `bubble export`).
func TestExportGuardLogic_CommitAheadOfUnmovedHostSucceeds(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available on PATH")
	}

	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "config", "commit.gpgsign", "false")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("base\n"), 0o644))
	runGit(t, dir, "add", "a.txt")
	runGit(t, dir, "commit", "-q", "-m", "base")
	hostHEAD := runGit(t, dir, "rev-parse", "HEAD")

	// Simulate committing inside the sandbox — host HEAD (captured above)
	// never moves.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("changed inside sandbox\n"), 0o644))
	runGit(t, dir, "add", "a.txt")
	runGit(t, dir, "commit", "-q", "-m", "sandbox commit")

	// The guard: must NOT fire (host HEAD is still an ancestor of the
	// sandbox's advanced HEAD).
	guardCmd := exec.Command("git", "merge-base", "--is-ancestor", hostHEAD, "HEAD")
	guardCmd.Dir = dir
	require.NoError(t, guardCmd.Run(), "guard must not fire when sandbox is merely ahead of an unmoved host HEAD")

	// The diff: must be taken against $HOST_HEAD, not the sandbox's own
	// advanced HEAD, so the committed change is actually captured.
	diffOut := runGit(t, dir, "diff", "--binary", hostHEAD)
	require.Contains(t, diffOut, "changed inside sandbox", "patch must contain the commit made inside the sandbox")
}

// TestExportGuardLogic_HostAdvancedPastSandboxFails proves the guard DOES
// fire for the genuine D-03 staleness case: the host has moved on since the
// sandbox was synced, so the sandbox's base commit is no longer the host's
// current HEAD.
func TestExportGuardLogic_HostAdvancedPastSandboxFails(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available on PATH")
	}

	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "config", "commit.gpgsign", "false")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("base\n"), 0o644))
	runGit(t, dir, "add", "a.txt")
	runGit(t, dir, "commit", "-q", "-m", "base")

	// Sandbox was synced at "base". Host now advances past it.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("host moved on\n"), 0o644))
	runGit(t, dir, "add", "a.txt")
	runGit(t, dir, "commit", "-q", "-m", "host advanced")
	hostHEAD := runGit(t, dir, "rev-parse", "HEAD")

	// Simulate the sandbox's own separate commit made from the stale
	// "base" state (a sibling commit, not a descendant of the host's new
	// HEAD) — genuine divergence.
	runGit(t, dir, "checkout", "-q", "-b", "sandbox-branch", "HEAD~1")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("sandbox change\n"), 0o644))
	runGit(t, dir, "add", "a.txt")
	runGit(t, dir, "commit", "-q", "-m", "sandbox commit from stale base")

	guardCmd := exec.Command("git", "merge-base", "--is-ancestor", hostHEAD, "HEAD")
	guardCmd.Dir = dir
	require.Error(t, guardCmd.Run(), "guard must fire when the host has advanced past the sandbox's synced base")
}
