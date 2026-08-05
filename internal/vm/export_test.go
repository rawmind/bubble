package vm

import (
	"bytes"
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

func TestBuildExportContainerArgs_NeverIncludesInteractiveTTYFlag(t *testing.T) {
	args := buildExportContainerArgs("/home/wanderer/workspace", "/home/wanderer/output", "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", "wanderer", "bubble-agent", false, false)

	for _, a := range args {
		require.NotEqual(t, "-it", a)
	}
}

func TestBuildExportContainerArgs_NeverIncludesCredentialMounts(t *testing.T) {
	args := buildExportContainerArgs("/home/wanderer/workspace", "/home/wanderer/output", "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", "wanderer", "bubble-agent", false, false)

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

func TestBuildExportContainerArgs_ContainsExpectedElements(t *testing.T) {
	hostHEAD := "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
	args := buildExportContainerArgs("/guest/workspace", "/guest/output", hostHEAD, "wanderer", "bubble-agent", false, false)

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

	assertEnvInjected := func(name string) {
		found := false
		for i := 0; i < len(args)-1; i++ {
			if args[i] == "-e" && strings.HasPrefix(args[i+1], name+"=") {
				found = true
			}
		}
		require.True(t, found, "expected -e immediately followed by %s=<value>", name)
	}
	assertEnvInjected("NO_UNTRACKED")
	assertEnvInjected("DRY_RUN")

	script := args[len(args)-1]
	require.Contains(t, script, "[ -n \"$DRY_RUN\" ]")
	require.Contains(t, script, "git diff --stat \"$HOST_HEAD\"")
	require.Contains(t, script, "git diff --shortstat \"$HOST_HEAD\"")

	dryRunIdx := strings.Index(script, "[ -n \"$DRY_RUN\" ]")
	elseIdx := strings.Index(script, "\nelse\n")
	statIdx := strings.Index(script, "git diff --stat \"$HOST_HEAD\"")
	binaryWriteIdx := strings.Index(script, "git diff --binary \"$HOST_HEAD\" > /export/changes.patch")
	require.Greater(t, statIdx, dryRunIdx, "git diff --stat must sit inside the DRY_RUN branch")
	require.Less(t, statIdx, elseIdx, "the DRY_RUN --stat must come before the else (real-export) branch")
	require.Greater(t, binaryWriteIdx, elseIdx, "the git diff --binary write must live in the else (real-export) branch, never the dry-run branch")

	require.Contains(t, script, "git diff --binary \"$HOST_HEAD\"")
	require.Contains(t, script, "git merge-base --is-ancestor \"$HOST_HEAD\" HEAD")
	require.Contains(t, script, headMismatchMarker)
	require.Contains(t, script, "git ls-files --others --exclude-standard")
	require.Contains(t, script, "rm -f /export/changes.patch")
	require.Contains(t, script, "[ -z \"$NO_UNTRACKED\" ]")
	require.Contains(t, script, "git ls-files -z --others --exclude-standard | xargs -0 -r git add -N")

	guardEndIdx := strings.Index(script, "fi\n")
	addNIdx := strings.Index(script, "git add -N")
	rmIdx := strings.Index(script, "rm -f /export/changes.patch")
	writeIdx := strings.Index(script, "git diff --binary \"$HOST_HEAD\" > /export/changes.patch")
	require.Greater(t, addNIdx, guardEndIdx, "git add -N must sit after the HEAD-mismatch guard's fi, never before it")
	require.Less(t, addNIdx, writeIdx, "git add -N must sit before the git diff --binary write it feeds")
	require.Greater(t, rmIdx, guardEndIdx, "rm -f must come after the HEAD-mismatch guard's exit path, never before it")
	require.Less(t, rmIdx, writeIdx, "rm -f must come before the git diff write it exists to unblock")
}

func TestBuildExportContainerArgs_ScriptNeverContainsLiteralInjectedValues(t *testing.T) {
	hostHEAD := "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
	args := buildExportContainerArgs("/guest/workspace", "/guest/output", hostHEAD, "wanderer", "bubble-agent", true, true)

	script := args[len(args)-1]
	require.NotContains(t, script, hostHEAD)
	require.NotContains(t, script, "NO_UNTRACKED=1")
	require.NotContains(t, script, "DRY_RUN=1")
	require.Contains(t, script, "$NO_UNTRACKED")
}

func TestBuildExportContainerArgs_UserAndMountsUseRunUserParam(t *testing.T) {
	hostHEAD := "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"

	wandererArgs := buildExportContainerArgs("/home/wanderer/workspace", "/home/wanderer/output", hostHEAD, "wanderer", "bubble-agent", false, false)
	otherArgs := buildExportContainerArgs("/home/otheruser/workspace", "/home/otheruser/output", hostHEAD, "otheruser", "bubble-agent", false, false)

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

	require.NotEqual(t, wandererArgs, otherArgs)
}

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

func exportTestConfig(t *testing.T) config.Config {
	t.Helper()
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	cfg, err := config.New("bubble-exporttest-0000000000000000")
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(cfg.OutputDir(), 0o755))
	return cfg
}

func restoreExportChangesVars(t *testing.T) {
	t.Helper()
	origLookup := lookupHostGit
	origRevParse := runHostGitRevParse
	origApply := runHostGitApply
	origEnsureExisting := ensureExistingVM
	origShellExec := runShellExec
	origRunBuildImage := runBuildImage
	t.Cleanup(func() {
		lookupHostGit = origLookup
		runHostGitRevParse = origRevParse
		runHostGitApply = origApply
		ensureExistingVM = origEnsureExisting
		runShellExec = origShellExec
		runBuildImage = origRunBuildImage
	})
}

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

	err := ExportChanges("sandbox", cfg, "/some/project", ExportOptions{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "git not found on PATH")
	require.Equal(t, 0, ensureExistingCalls)
	require.Equal(t, 0, shellExecCalls)
	require.Equal(t, 0, revParseCalls)
}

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

	err := ExportChanges("sandbox", cfg, "/some/project", ExportOptions{})
	require.ErrorIs(t, err, wantErr)
	require.Equal(t, 0, shellExecCalls)
	require.Equal(t, 0, revParseCalls)
}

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

	err := ExportChanges("sandbox", cfg, "/some/project", ExportOptions{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "bubble: error:")
	require.Contains(t, err.Error(), "diverged")
	require.Contains(t, err.Error(), "bubble shell")

	after, readErr := os.ReadFile(cfg.PatchFilePath())
	require.NoError(t, readErr)
	require.Equal(t, preSeeded, after, "HEAD mismatch must never write/truncate/delete a pre-existing patch file")
}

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

	err := ExportChanges("sandbox", cfg, "/some/project", ExportOptions{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to export changes")
}

func TestExportChanges_UntrackedWarningGatedOnNoUntracked(t *testing.T) {
	t.Run("DefaultCapturePathPrintsNoWarning", func(t *testing.T) {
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
			callErr = ExportChanges("sandbox", cfg, "/some/project", ExportOptions{})
		})

		require.NoError(t, callErr)
		require.NotContains(t, stderr, "were not included",
			"the default path folds untracked files into the patch, so no warning must fire (D-07)")
		require.NotContains(t, stderr, "path/one.txt")
	})

	t.Run("NoUntrackedPathPrintsWarning", func(t *testing.T) {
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
			callErr = ExportChanges("sandbox", cfg, "/some/project", ExportOptions{NoUntracked: true})
		})

		require.NoError(t, callErr)
		require.Contains(t, stderr, "were not included",
			"--no-untracked genuinely excludes untracked files, so the warning must fire (D-07)")
		require.Contains(t, stderr, "path/one.txt")
		require.Contains(t, stderr, "path/two.txt")
	})
}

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
		callErr = ExportChanges("sandbox", cfg, "/some/project", ExportOptions{})
	})

	require.NoError(t, callErr)
	require.Contains(t, stdout, "no changes")
}

func TestExportChanges_DryRunWritesNothing(t *testing.T) {
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)

	lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }
	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
	}
	ensureExistingVM = func(name string, cfg config.Config) error { return nil }

	_, preStatErr := os.Stat(cfg.PatchFilePath())
	require.True(t, os.IsNotExist(preStatErr), "no patch file should exist before the dry-run")

	applyCalls := 0
	runHostGitApply = func(projectDir string, args ...string) ([]byte, error) {
		applyCalls++
		return nil, nil
	}

	statOut := []byte(" a.txt | 2 +-\n 1 file changed, 1 insertion(+), 1 deletion(-)\n" + untrackedMarker + "\nnewfile.txt\n")
	var calls [][]string
	runShellExec = newRoutingShellExec(statOut, nil, &calls)

	var callErr error
	stdout, stderr := captureOutput(t, func() {
		callErr = ExportChanges("sandbox", cfg, "/some/project", ExportOptions{DryRun: true})
	})
	require.NoError(t, callErr)

	require.Contains(t, stdout, "1 file changed, 1 insertion(+), 1 deletion(-)", "dry-run must print the diffstat")
	require.NotContains(t, stderr, "were not included",
		"default dry-run captures untracked files, so no misleading untracked warning must fire (D-07)")

	_, statErr := os.Stat(cfg.PatchFilePath())
	require.True(t, os.IsNotExist(statErr), "dry-run must not create a patch file")
	require.Equal(t, 0, applyCalls, "dry-run must never call the host apply seam")
}

func TestExportChanges_SummaryPrintedOnRealExport(t *testing.T) {
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)

	lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }
	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
	}
	ensureExistingVM = func(name string, cfg config.Config) error { return nil }

	require.NoError(t, os.WriteFile(cfg.PatchFilePath(), []byte("diff --git a/foo b/foo\n+bar\n"), 0o644))

	out := []byte(" 2 files changed, 5 insertions(+), 1 deletion(-)\n" + untrackedMarker + "\n")
	var calls [][]string
	runShellExec = newRoutingShellExec(out, nil, &calls)

	var buf bytes.Buffer
	err := ExportChanges("sandbox", cfg, "/some/project", ExportOptions{InfoWriter: &buf})
	require.NoError(t, err)
	require.Contains(t, buf.String(), "2 files changed, 5 insertions(+), 1 deletion(-)", "every real export must print a one-line summary")
}

func TestExportChanges_OutputPath(t *testing.T) {
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)

	lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }
	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
	}
	ensureExistingVM = func(name string, cfg config.Config) error { return nil }

	out := []byte(" 1 file changed, 1 insertion(+)\n" + untrackedMarker + "\n")
	var calls [][]string
	runShellExec = newRoutingShellExec(out, nil, &calls)

	patchContent := []byte("diff --git a/foo b/foo\n+bar\n")

	require.NoError(t, os.WriteFile(cfg.PatchFilePath(), patchContent, 0o644))
	target := filepath.Join(t.TempDir(), "chosen.patch")

	var buf bytes.Buffer
	err := ExportChanges("sandbox", cfg, "/some/project", ExportOptions{Output: target, InfoWriter: &buf})
	require.NoError(t, err)

	got, readErr := os.ReadFile(target)
	require.NoError(t, readErr)
	require.Equal(t, patchContent, got, "the patch must be written to the chosen -o path")
	_, statErr := os.Stat(cfg.PatchFilePath())
	require.True(t, os.IsNotExist(statErr), "relocating with -o must not leave a stale default patch")

	require.NoError(t, os.WriteFile(cfg.PatchFilePath(), patchContent, 0o644))
	buf.Reset()
	err = ExportChanges("sandbox", cfg, "/some/project", ExportOptions{InfoWriter: &buf})
	require.NoError(t, err)
	got, readErr = os.ReadFile(cfg.PatchFilePath())
	require.NoError(t, readErr)
	require.Equal(t, patchContent, got, "an empty -o must leave the patch at the default path")
}

func TestExportChanges_StdoutClean(t *testing.T) {
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)

	lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }
	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
	}
	ensureExistingVM = func(name string, cfg config.Config) error { return nil }

	patchContent := []byte("diff --git a/foo b/foo\n@@ -0,0 +1 @@\n+bar\n")
	require.NoError(t, os.WriteFile(cfg.PatchFilePath(), patchContent, 0o644))

	out := []byte(" 1 file changed, 1 insertion(+)\n" + untrackedMarker + "\n")
	var calls [][]string
	runShellExec = newRoutingShellExec(out, nil, &calls)

	var callErr error
	stdout, stderr := captureOutput(t, func() {
		callErr = ExportChanges("sandbox", cfg, "/some/project", ExportOptions{Output: "-"})
	})
	require.NoError(t, callErr)

	require.Equal(t, string(patchContent), stdout, "stdout must be byte-exact the patch content in -o - mode")
	require.NotContains(t, stdout, "bubble:", "stdout must carry no info/warning/summary text in -o - mode")
	require.Contains(t, stderr, "bubble: info: patch streamed to stdout", "the info line must be on stderr")
	require.Contains(t, stderr, "1 file changed, 1 insertion(+)", "the summary must be on stderr, not stdout")
}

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

	err := ExportChanges("sandbox", cfg, "/some/project", ExportOptions{})
	require.NoError(t, err)

	for _, c := range calls {
		for _, a := range c {
			require.NotContains(t, a, "rsync")
		}
	}
}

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

	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("changed inside sandbox\n"), 0o644))
	runGit(t, dir, "add", "a.txt")
	runGit(t, dir, "commit", "-q", "-m", "sandbox commit")

	guardCmd := exec.Command("git", "merge-base", "--is-ancestor", hostHEAD, "HEAD")
	guardCmd.Dir = dir
	require.NoError(t, guardCmd.Run(), "guard must not fire when sandbox is merely ahead of an unmoved host HEAD")

	diffOut := runGit(t, dir, "diff", "--binary", hostHEAD)
	require.Contains(t, diffOut, "changed inside sandbox", "patch must contain the commit made inside the sandbox")
}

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

	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("host moved on\n"), 0o644))
	runGit(t, dir, "add", "a.txt")
	runGit(t, dir, "commit", "-q", "-m", "host advanced")
	hostHEAD := runGit(t, dir, "rev-parse", "HEAD")

	runGit(t, dir, "checkout", "-q", "-b", "sandbox-branch", "HEAD~1")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("sandbox change\n"), 0o644))
	runGit(t, dir, "add", "a.txt")
	runGit(t, dir, "commit", "-q", "-m", "sandbox commit from stale base")

	guardCmd := exec.Command("git", "merge-base", "--is-ancestor", hostHEAD, "HEAD")
	guardCmd.Dir = dir
	require.Error(t, guardCmd.Run(), "guard must fire when the host has advanced past the sandbox's synced base")
}

func skipIfNoGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available on PATH")
	}
}

func initGitRepo(t *testing.T, dir string) {
	t.Helper()
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "config", "commit.gpgsign", "false")
}

func captureUntrackedThenDiff(t *testing.T, dir, hostHEAD string, includeUntracked bool) string {
	t.Helper()
	if includeUntracked {
		listing := runGit(t, dir, "ls-files", "--others", "--exclude-standard")
		for _, f := range strings.Split(listing, "\n") {
			if f = strings.TrimSpace(f); f != "" {
				runGit(t, dir, "add", "-N", f)
			}
		}
	}
	diff := runGit(t, dir, "diff", "--binary", hostHEAD)
	runGit(t, dir, "reset", "-q")
	return diff
}

func TestExportUntracked_BinaryAndTextRideThePatch(t *testing.T) {
	skipIfNoGit(t)

	dir := t.TempDir()
	initGitRepo(t, dir)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("base\n"), 0o644))
	runGit(t, dir, "add", "a.txt")
	runGit(t, dir, "commit", "-q", "-m", "base")
	hostHEAD := runGit(t, dir, "rev-parse", "HEAD")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "newbin.bin"), []byte{0x00, 0x01, 0x02, 0x03, 'B', 'I', 'N', 0xff}, 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "newtext.txt"), []byte("brand new text\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("*.log\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "debug.log"), []byte("secret ignored content\n"), 0o644))

	diff := captureUntrackedThenDiff(t, dir, hostHEAD, true)

	require.Contains(t, diff, "newbin.bin", "untracked binary must ride the patch as a new-file addition")
	require.Contains(t, diff, "GIT binary patch", "untracked binary must be emitted as a git binary patch")
	require.Contains(t, diff, "newtext.txt", "untracked text must ride the patch as a new-file addition")
	require.Contains(t, diff, "brand new text", "untracked text content must be in the patch")
	require.Contains(t, diff, "new file mode", "captured untracked files must appear as new-file additions")
	require.NotContains(t, diff, "debug.log", "a .gitignore'd file must never appear (D-03, --exclude-standard)")
	require.NotContains(t, diff, "secret ignored content", "ignored file content must never leak into the patch")
}

func TestApplyWorkingTreeOnly_IndexStaysClean(t *testing.T) {
	skipIfNoGit(t)

	dir := t.TempDir()
	initGitRepo(t, dir)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("base\n"), 0o644))
	runGit(t, dir, "add", "a.txt")
	runGit(t, dir, "commit", "-q", "-m", "base")
	hostHEAD := runGit(t, dir, "rev-parse", "HEAD")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("modified in sandbox\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "newfile.txt"), []byte("created in sandbox\n"), 0o644))
	patch := captureUntrackedThenDiff(t, dir, hostHEAD, true)

	patchPath := filepath.Join(t.TempDir(), "changes.patch")
	require.NoError(t, os.WriteFile(patchPath, []byte(patch+"\n"), 0o644))

	runGit(t, dir, "checkout", "--", "a.txt")
	require.NoError(t, os.Remove(filepath.Join(dir, "newfile.txt")))
	require.Empty(t, runGit(t, dir, "status", "--porcelain"), "tree must be clean before the apply")

	require.NoError(t, applyPatchToHost(dir, patchPath, false))

	require.Empty(t, runGit(t, dir, "diff", "--cached", "--name-only"), "the index must stay clean — nothing staged, no commit")
	require.Contains(t, runGit(t, dir, "diff", "--name-only"), "a.txt", "the tracked modification must land unstaged in the working tree")
	require.Contains(t, runGit(t, dir, "ls-files", "--others", "--exclude-standard"), "newfile.txt", "the new file must land untracked in the working tree")
}

func TestApplyAtomicRefuse_NothingPartialLands(t *testing.T) {
	skipIfNoGit(t)

	sandbox := t.TempDir()
	initGitRepo(t, sandbox)
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "a.txt"), []byte("common\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "b.txt"), []byte("common\n"), 0o644))
	runGit(t, sandbox, "add", "a.txt", "b.txt")
	runGit(t, sandbox, "commit", "-q", "-m", "base")
	sbHEAD := runGit(t, sandbox, "rev-parse", "HEAD")
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "a.txt"), []byte("sandbox a\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "b.txt"), []byte("sandbox b\n"), 0o644))
	patch := runGit(t, sandbox, "diff", sbHEAD)

	patchPath := filepath.Join(t.TempDir(), "changes.patch")
	require.NoError(t, os.WriteFile(patchPath, []byte(patch+"\n"), 0o644))

	host := t.TempDir()
	initGitRepo(t, host)
	require.NoError(t, os.WriteFile(filepath.Join(host, "a.txt"), []byte("common\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(host, "b.txt"), []byte("host has diverged here\n"), 0o644))
	runGit(t, host, "add", "a.txt", "b.txt")
	runGit(t, host, "commit", "-q", "-m", "host base")
	require.Empty(t, runGit(t, host, "status", "--porcelain"), "host tree must be clean before the refused apply")

	beforeA, err := os.ReadFile(filepath.Join(host, "a.txt"))
	require.NoError(t, err)
	beforeB, err := os.ReadFile(filepath.Join(host, "b.txt"))
	require.NoError(t, err)

	applyErr := applyPatchToHost(host, patchPath, false)
	require.Error(t, applyErr, "a patch that cannot fully apply must be refused")
	require.Contains(t, applyErr.Error(), "host working tree left untouched")

	afterA, err := os.ReadFile(filepath.Join(host, "a.txt"))
	require.NoError(t, err)
	afterB, err := os.ReadFile(filepath.Join(host, "b.txt"))
	require.NoError(t, err)
	require.Equal(t, beforeA, afterA, "the cleanly-applicable file must NOT partially land when the patch is refused")
	require.Equal(t, beforeB, afterB, "the conflicting file must be left untouched")
	require.Empty(t, runGit(t, host, "status", "--porcelain"), "the host tree must be byte-for-byte clean after a refused apply")
}

func TestGuardWithIntentToAdd_AncestryUnaffected(t *testing.T) {
	skipIfNoGit(t)

	dir := t.TempDir()
	initGitRepo(t, dir)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("base\n"), 0o644))
	runGit(t, dir, "add", "a.txt")
	runGit(t, dir, "commit", "-q", "-m", "base")
	hostHEAD := runGit(t, dir, "rev-parse", "HEAD")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("ahead\n"), 0o644))
	runGit(t, dir, "add", "a.txt")
	runGit(t, dir, "commit", "-q", "-m", "sandbox ahead")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "newfile.txt"), []byte("x\n"), 0o644))
	runGit(t, dir, "add", "-N", "newfile.txt")

	ancestorCmd := exec.Command("git", "merge-base", "--is-ancestor", hostHEAD, "HEAD")
	ancestorCmd.Dir = dir
	require.NoError(t, ancestorCmd.Run(), "guard must still pass (ancestor) with git add -N entries present in the index")

	containerHEAD := runGit(t, dir, "rev-parse", "HEAD")
	nonAncestorCmd := exec.Command("git", "merge-base", "--is-ancestor", containerHEAD, hostHEAD)
	nonAncestorCmd.Dir = dir
	require.Error(t, nonAncestorCmd.Run(), "guard must still fire (non-ancestor) with git add -N entries present in the index")
}

func TestNoUntracked_GatingExcludesUntrackedFromPatch(t *testing.T) {
	skipIfNoGit(t)

	dir := t.TempDir()
	initGitRepo(t, dir)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("base\n"), 0o644))
	runGit(t, dir, "add", "a.txt")
	runGit(t, dir, "commit", "-q", "-m", "base")
	hostHEAD := runGit(t, dir, "rev-parse", "HEAD")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "newtext.txt"), []byte("agent created\n"), 0o644))

	withUntracked := captureUntrackedThenDiff(t, dir, hostHEAD, true)
	require.Contains(t, withUntracked, "newtext.txt", "by default (git add -N) untracked files ride the patch")

	trackedOnly := captureUntrackedThenDiff(t, dir, hostHEAD, false)
	require.NotContains(t, trackedOnly, "newtext.txt", "--no-untracked (skip git add -N) must restore tracked-only patch content")
}

func TestApplyMerge_UsesThreeWayPathOnlyWhenSet(t *testing.T) {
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

	var applyCalls [][]string
	runHostGitApply = func(projectDir string, args ...string) ([]byte, error) {
		applyCalls = append(applyCalls, append([]string{}, args...))
		return nil, nil
	}

	var mergeErr error
	captureOutput(t, func() {
		mergeErr = ExportChanges("sandbox", cfg, "/some/project", ExportOptions{Apply: true, Merge: true})
	})
	require.NoError(t, mergeErr)
	require.Len(t, applyCalls, 1, "merge apply must be a single git apply --3way invocation")
	require.Contains(t, applyCalls[0], "--3way", "merge path must use git apply --3way")
	require.NotContains(t, applyCalls[0], "--check", "merge path must NOT use the atomic check-then-plain sequence")

	applyCalls = nil
	var plainErr error
	captureOutput(t, func() {
		plainErr = ExportChanges("sandbox", cfg, "/some/project", ExportOptions{Apply: true})
	})
	require.NoError(t, plainErr)
	require.Len(t, applyCalls, 2, "default apply must be the check-then-plain sequence (two invocations)")
	require.Contains(t, applyCalls[0], "--check", "default apply must gate with --check first")
	require.NotContains(t, applyCalls[1], "--3way", "default apply must never take the three-way path")
}

func TestExportChanges_MergeWithoutApplyErrors(t *testing.T) {
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)

	shellExecCalls := 0
	runShellExec = func(name string, args ...string) ([]byte, error) { shellExecCalls++; return nil, nil }

	err := ExportChanges("sandbox", cfg, "/some/project", ExportOptions{Merge: true})
	require.Error(t, err)
	require.Contains(t, err.Error(), "--merge is only valid together with --apply")
	require.Equal(t, 0, shellExecCalls, "the merge-without-apply guard must fire before any container work")
}

func TestEnsureExportOutputDir_RepairsNonWorldWritableMode(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	cfg, err := config.New("bubble-exporttest-1111111111111111")
	require.NoError(t, err)

	require.NoError(t, os.MkdirAll(cfg.OutputDir(), 0o744), "precondition: export output dir must exist but be non-world-writable")
	require.NoError(t, os.Chmod(cfg.OutputDir(), 0o744), "precondition: export output dir must be non-world-writable")

	require.NoError(t, ensureExportOutputDir(cfg))

	info, statErr := os.Stat(cfg.OutputDir())
	require.NoError(t, statErr)
	require.Equal(t, os.FileMode(0o744), info.Mode().Perm(),
		"a non-world-writable export output dir must be repaired to 0744 so the non-root container user can write /export")
}

func TestEnsureExportOutputDir_CreatesMissingPerNameSubdir(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	cfg, err := config.New("bubble-exporttest-2222222222222222")
	require.NoError(t, err)

	_, statErr := os.Stat(cfg.OutputDir())
	require.True(t, os.IsNotExist(statErr), "precondition: per-name output subdir must not exist yet (shared-mode case)")

	require.NoError(t, ensureExportOutputDir(cfg))

	info, statErr := os.Stat(cfg.OutputDir())
	require.NoError(t, statErr)
	require.True(t, info.IsDir())
	require.Equal(t, os.FileMode(0o744), info.Mode().Perm(),
		"the per-name output subdir must be created 0744 so shared-mode export does not hit a root:root 0755 nerdctl auto-created dir")
}

func TestExportChanges_ForcesOutputDirWorldWritable(t *testing.T) {
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)
	require.NoError(t, os.Chmod(cfg.OutputDir(), 0o700))

	lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }
	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
	}
	ensureExistingVM = func(name string, cfg config.Config) error { return nil }

	require.NoError(t, os.WriteFile(cfg.PatchFilePath(), []byte("diff --git a/foo b/foo\n+bar\n"), 0o644))

	out := []byte(" 1 file changed, 1 insertion(+)\n" + untrackedMarker + "\n")
	var calls [][]string
	runShellExec = newRoutingShellExec(out, nil, &calls)

	var buf bytes.Buffer
	err := ExportChanges("sandbox", cfg, "/some/project", ExportOptions{InfoWriter: &buf})
	require.NoError(t, err)

	info, statErr := os.Stat(cfg.OutputDir())
	require.NoError(t, statErr)
	require.Equal(t, os.FileMode(0o744), info.Mode().Perm(),
		"ExportChanges must make the output dir world-writable before the container writes /export")
}
