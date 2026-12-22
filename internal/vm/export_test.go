package vm

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
)

func TestBuildExportContainerArgs_NeverIncludesInteractiveTTYFlag(t *testing.T) {
	args := buildExportContainerArgs("/home/wanderer/workspace", "/home/wanderer/bubble", "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", "wanderer", "bubble-testproj-0000000000000000", "bubble-agent", false, false)

	for _, a := range args {
		require.NotEqual(t, "-it", a)
	}
}

func TestBuildExportContainerArgs_NeverIncludesCredentialMounts(t *testing.T) {
	args := buildExportContainerArgs("/home/wanderer/workspace", "/home/wanderer/bubble", "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", "wanderer", "bubble-testproj-0000000000000000", "bubble-agent", false, false)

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
	args := buildExportContainerArgs("/guest/workspace", "/home/wanderer/bubble", hostHEAD, "wanderer", "bubble-testproj-0000000000000000", "bubble-agent", false, false)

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

	for _, a := range args {
		require.NotContains(t, a, ":/export", "the export container must not mount any host-visible directory; the patch travels over stdout")
	}
	require.Equal(t, 1, countOccurrences(args, "-v"), "exactly one -v: the workspace")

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
	const patchLine = "GIT_INDEX_FILE=\"$EXPORT_INDEX\" git diff --no-ext-diff --no-textconv --no-renames --no-color --src-prefix=a/ --dst-prefix=b/ --binary \"$HOST_HEAD\"\n"
	const statLine = "GIT_INDEX_FILE=\"$EXPORT_INDEX\" git diff --no-ext-diff --no-textconv --no-renames --no-color --src-prefix=a/ --dst-prefix=b/ --stat \"$HOST_HEAD\" >&2\n"
	require.Contains(t, script, "[ -n \"$DRY_RUN\" ]")
	require.Contains(t, script, statLine)
	require.Contains(t, script, "GIT_INDEX_FILE=\"$EXPORT_INDEX\" git diff --no-ext-diff --no-textconv --no-renames --no-color --src-prefix=a/ --dst-prefix=b/ --shortstat \"$HOST_HEAD\" >&2\n")
	require.Contains(t, script, patchLine, "the patch is the only thing written to stdout")

	dryRunIdx := strings.Index(script, "[ -n \"$DRY_RUN\" ]")
	elseIdx := strings.Index(script, "\nelse\n")
	statIdx := strings.Index(script, statLine)
	patchIdx := strings.Index(script, patchLine)
	require.Greater(t, statIdx, dryRunIdx, "git diff --stat must sit inside the DRY_RUN branch")
	require.Less(t, statIdx, elseIdx, "the DRY_RUN --stat must come before the else (real-export) branch")
	require.Greater(t, patchIdx, elseIdx, "the patch must be emitted only in the real-export branch")

	require.Contains(t, script, "git merge-base --is-ancestor \"$HOST_HEAD\" HEAD")
	require.Contains(t, script, headMismatchMarker)
	require.NotContains(t, script, "git reset", "the agent's own index must never be reset by an export")
	require.Contains(t, script, "echo \""+untrackedMarker+"\" >&2\n")
	require.Contains(t, script, "git ls-files --others --exclude-standard >&2\n")
	require.NotContains(t, script, "/export")
	require.Contains(t, script, "[ -z \"$NO_UNTRACKED\" ]")
	require.Contains(t, script, "git ls-files -z --others --exclude-standard | GIT_INDEX_FILE=\"$EXPORT_INDEX\" xargs -0 -r git add -N")

	guardEndIdx := strings.Index(script, "fi\n")
	addNIdx := strings.Index(script, "git add -N")
	require.Greater(t, addNIdx, guardEndIdx, "git add -N must sit after the HEAD-mismatch guard's fi, never before it")
	require.Less(t, addNIdx, patchIdx, "git add -N must sit before the git diff --binary it feeds")
}

func TestBuildExportContainerArgs_DisablesGitCodeExecutionHooks(t *testing.T) {
	args := buildExportContainerArgs("/guest/workspace", "/home/wanderer/bubble", "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", "wanderer", "bubble-testproj-0000000000000000", "bubble-agent", false, false)
	env := map[string]bool{}
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "-e" {
			env[args[i+1]] = true
		}
	}
	for _, want := range []string{
		"GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=core.fsmonitor", "GIT_CONFIG_VALUE_0=false",
		"GIT_CONFIG_KEY_1=core.hooksPath", "GIT_CONFIG_VALUE_1=/dev/null",
		"GIT_PAGER=cat",
	} {
		require.True(t, env[want], "missing -e %s: the sandbox controls .git/config, so these must be overridden for every git call, including the one xargs runs", want)
	}
}

func TestBuildExportContainerArgs_ScriptNeverContainsLiteralInjectedValues(t *testing.T) {
	hostHEAD := "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
	args := buildExportContainerArgs("/guest/workspace", "/home/wanderer/bubble", hostHEAD, "wanderer", "bubble-testproj-0000000000000000", "bubble-agent", true, true)

	script := args[len(args)-1]
	require.NotContains(t, script, hostHEAD)
	require.NotContains(t, script, "NO_UNTRACKED=1")
	require.NotContains(t, script, "DRY_RUN=1")
	require.Contains(t, script, "$NO_UNTRACKED")
}

func TestBuildExportContainerArgs_UserAndMountsUseRunUserParam(t *testing.T) {
	hostHEAD := "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"

	wandererArgs := buildExportContainerArgs("/home/wanderer/workspace", "/home/wanderer/bubble", hostHEAD, "wanderer", "bubble-testproj-0000000000000000", "bubble-agent", false, false)
	otherArgs := buildExportContainerArgs("/home/otheruser/workspace", "/home/otheruser/bubble", hostHEAD, "otheruser", "bubble-testproj-0000000000000000", "bubble-agent", false, false)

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

func TestBuildExportContainerArgs_CarriesProjectLabel(t *testing.T) {
	const project = "bubble-testproj-0000000000000000"
	hostHEAD := "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
	args := buildExportContainerArgs("/guest/workspace", "/home/wanderer/bubble", hostHEAD, "wanderer", project, "bubble-agent", false, false)

	indexOf := func(want string) int {
		for i, a := range args {
			if a == want {
				return i
			}
		}
		return -1
	}

	labelIdx := -1
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "--label" && args[i+1] == "bubble.export="+project {
			labelIdx = i
		}
	}
	require.GreaterOrEqual(t, labelIdx, 0,
		"without a project-scoped label a reset cannot tell an export of this project from a sibling's, and refuses for neither")

	runtimeIdx := indexOf("--runtime")
	require.GreaterOrEqual(t, runtimeIdx, 0, "the export container must still run under a runtime flag")
	require.Equal(t, "runsc", args[runtimeIdx+1])

	nnpIdx := indexOf("--security-opt=no-new-privileges")
	require.GreaterOrEqual(t, nnpIdx, 0)

	userIdx := indexOf("--user")
	require.GreaterOrEqual(t, userIdx, 0)
	require.Equal(t, "wanderer", args[userIdx+1])

	require.Greater(t, nnpIdx, runtimeIdx, "the hardening flags must keep their existing relative order")
	require.Greater(t, userIdx, nnpIdx, "the hardening flags must keep their existing relative order")
	require.Greater(t, labelIdx, userIdx, "the label belongs with the other identity flags, after --user")

	script := args[len(args)-1]
	require.Contains(t, script, "git merge-base --is-ancestor \"$HOST_HEAD\" HEAD",
		"the HEAD-divergence guard must be untouched by the label addition")
	require.Contains(t, script, headMismatchMarker)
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
	origExportContainer := runExportContainer
	origList := runRsyncList
	origNumstat := runHostGitApplyNumstat
	runRsyncList = func(...string) ([]byte, error) { return nil, nil }
	runHostGitApplyNumstat = func(patch []byte, reverse bool) ([]byte, error) {
		var entries []string
		for _, line := range strings.Split(string(patch), "\n") {
			names, ok := strings.CutPrefix(line, "diff --git a/")
			if !ok {
				continue
			}
			from, to, _ := strings.Cut(names, " b/")
			if reverse {
				to = from
			}
			entries = append(entries, "1\t1\t"+to+"\x00")
		}
		if reverse {
			slices.Reverse(entries)
		}
		return []byte(strings.Join(entries, "")), nil
	}
	t.Cleanup(func() {
		runRsyncList = origList
		runHostGitApplyNumstat = origNumstat
		runExportContainer = origExportContainer
		lookupHostGit = origLookup
		runHostGitRevParse = origRevParse
		runHostGitApply = origApply
		ensureExistingVM = origEnsureExisting
		runShellExec = origShellExec
		runBuildImage = origRunBuildImage
	})
}

func stubExportRun(t *testing.T, patch, diag []byte, exportErr error, calls *[][]string) {
	t.Helper()
	stubUnfinishedCopy(t, false)
	runShellExec = func(name string, args ...string) ([]byte, error) {
		*calls = append(*calls, append([]string{}, args...))
		switch {
		case len(args) >= 3 && args[0] == "sudo" && args[1] == "nerdctl" && args[2] == "image":
			return nil, nil
		case len(args) == 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME":
			return []byte("/home/wanderer\n"), nil
		default:
			return nil, fmt.Errorf("unexpected runShellExec call: %v", args)
		}
	}
	runExportContainer = func(name string, _ []byte, args ...string) ([]byte, []byte, error) {
		*calls = append(*calls, append([]string{}, args...))
		return patch, diag, exportErr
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

func TestResolveGuestHome_RejectsNonAbsoluteAnswer(t *testing.T) {
	orig := runShellOutput
	t.Cleanup(func() { runShellOutput = orig })

	cases := []struct {
		name   string
		stdout string
	}{
		{"empty answer", ""},
		{"whitespace only", "  \n\n"},
		{"a diagnostic instead of a path", "sudo: unable to resolve host bubble\n"},
		{"a relative path", "home/testuser\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runShellOutput = func(string, ...string) ([]byte, []byte, error) {
				return []byte(tc.stdout), nil, nil
			}

			_, err := resolveGuestHome("bubble-x-abc")
			require.Error(t, err,
				"the answer becomes the workspace path, the copy destination and the marker location, so a non-absolute one must fail here rather than downstream")
			require.Contains(t, err.Error(), "not an absolute path")
		})
	}
}

func TestResolveGuestHome_ReadsLastStdoutLineAndIgnoresStderr(t *testing.T) {
	orig := runShellOutput
	t.Cleanup(func() { runShellOutput = orig })

	runShellOutput = func(string, ...string) ([]byte, []byte, error) {
		return []byte("/home/testuser\n"), []byte("WARN[0000] `vmType: qemu` is discouraged\n"), nil
	}

	home, err := resolveGuestHome("bubble-x-abc")
	require.NoError(t, err)
	require.Equal(t, "/home/testuser", home)
}

func TestExportChanges_HostGitUnavailableReturnsImmediately(t *testing.T) {
	routeShellOutputToShellExec(t)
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
	routeShellOutputToShellExec(t)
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
	routeShellOutputToShellExec(t)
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
	stubExportRun(t, nil, mismatchOut, errors.New("exit status 17"), &calls)

	err := ExportChanges("sandbox", cfg, "/some/project", ExportOptions{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "bubble: error:")
	require.Contains(t, err.Error(), "diverged")
	require.Contains(t, err.Error(), "bubble reset")

	after, readErr := os.ReadFile(cfg.PatchFilePath())
	require.NoError(t, readErr)
	require.Equal(t, preSeeded, after, "HEAD mismatch must never write/truncate/delete a pre-existing patch file")
}

func TestExportChanges_HeadMismatchMessage(t *testing.T) {
	routeShellOutputToShellExec(t)
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)

	hostHEAD := "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
	lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }
	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte(hostHEAD + "\n"), nil
	}
	ensureExistingVM = func(name string, cfg config.Config) error { return nil }

	mismatchOut := []byte(headMismatchMarker + ": container=aaaa host=bbbb")
	var calls [][]string
	stubExportRun(t, nil, mismatchOut, errors.New("exit status 17"), &calls)

	err := ExportChanges("sandbox", cfg, "/some/project", ExportOptions{})
	require.Error(t, err)
	msg := err.Error()

	require.Contains(t, msg, "bubble: error:")
	require.Contains(t, msg, "diverged")
	require.Contains(t, msg, hostHEAD)
	require.Contains(t, msg, "container=aaaa host=bbbb")

	require.Contains(t, msg, "bubble reset",
		"the remediation must name the command that actually re-imports host files")
	require.NotContains(t, msg, "bubble shell",
		"shell entry resumes a populated workspace and never re-copies it, so it is not a fix")

	require.Contains(t, msg, "the host has moved on",
		"first divergence cause must still be offered")
	require.Contains(t, msg, "rewritten",
		"second divergence cause: the sandbox's own history was rewritten in place")
	require.Contains(t, msg, "reset discards",
		"the warning must describe what reset destroys, not a re-copy that no longer happens")
}

func TestExportChanges_GenericRunShellExecFailureWrapped(t *testing.T) {
	routeShellOutputToShellExec(t)
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)

	lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }
	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
	}
	ensureExistingVM = func(name string, cfg config.Config) error { return nil }

	var calls [][]string
	stubExportRun(t, nil, []byte("some unrelated failure"), errors.New("exit status 1"), &calls)

	err := ExportChanges("sandbox", cfg, "/some/project", ExportOptions{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to export changes")
}

func TestExportChanges_UntrackedWarningGatedOnNoUntracked(t *testing.T) {
	routeShellOutputToShellExec(t)
	t.Run("DefaultCapturePathPrintsNoWarning", func(t *testing.T) {
		restoreExportChangesVars(t)
		cfg := exportTestConfig(t)

		lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }
		runHostGitRevParse = func(projectDir string) ([]byte, error) {
			return []byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
		}
		ensureExistingVM = func(name string, cfg config.Config) error { return nil }

		untrackedOut := []byte("path/one.txt\npath/two.txt\n")
		var calls [][]string
		stubExportRun(t, []byte("diff --git a/foo b/foo\n"), untrackedOut, nil, &calls)

		var callErr error
		_, stderr := captureOutput(t, func() {
			callErr = ExportChanges("sandbox", cfg, "/some/project", ExportOptions{})
		})

		require.NoError(t, callErr)
		require.NotContains(t, stderr, "were not included",
			"the default path folds untracked files into the patch, so no warning must fire")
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

		untrackedOut := []byte("path/one.txt\npath/two.txt\n")
		var calls [][]string
		stubExportRun(t, []byte("diff --git a/foo b/foo\n"), untrackedOut, nil, &calls)

		var callErr error
		_, stderr := captureOutput(t, func() {
			callErr = ExportChanges("sandbox", cfg, "/some/project", ExportOptions{NoUntracked: true})
		})

		require.NoError(t, callErr)
		require.Contains(t, stderr, "were not included",
			"--no-untracked genuinely excludes untracked files, so the warning must fire")
		require.Contains(t, stderr, "path/one.txt")
		require.Contains(t, stderr, "path/two.txt")
	})
}

func TestExportChanges_EmptyDiffPrintsNoChangesMessage(t *testing.T) {
	routeShellOutputToShellExec(t)
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)

	lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }
	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
	}
	ensureExistingVM = func(name string, cfg config.Config) error { return nil }

	var calls [][]string
	stubExportRun(t, []byte{}, []byte(""), nil, &calls)

	var callErr error
	stdout, _ := captureOutput(t, func() {
		callErr = ExportChanges("sandbox", cfg, "/some/project", ExportOptions{})
	})

	require.NoError(t, callErr)
	require.Contains(t, stdout, "no changes")
}

func TestExportChanges_DryRunWritesNothing(t *testing.T) {
	routeShellOutputToShellExec(t)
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
	runHostGitApply = func(projectDir string, patch []byte, args ...string) ([]byte, error) {
		applyCalls++
		return nil, nil
	}

	statOut := []byte(" a.txt | 2 +-\n 1 file changed, 1 insertion(+), 1 deletion(-)\n" + untrackedMarker + "\nnewfile.txt\n")
	var calls [][]string
	stubExportRun(t, nil, statOut, nil, &calls)

	var callErr error
	stdout, stderr := captureOutput(t, func() {
		callErr = ExportChanges("sandbox", cfg, "/some/project", ExportOptions{DryRun: true})
	})
	require.NoError(t, callErr)

	require.Contains(t, stdout, "1 file changed, 1 insertion(+), 1 deletion(-)", "dry-run must print the diffstat")
	require.NotContains(t, stderr, "were not included",
		"default dry-run captures untracked files, so no misleading untracked warning must fire")

	_, statErr := os.Stat(cfg.PatchFilePath())
	require.True(t, os.IsNotExist(statErr), "dry-run must not create a patch file")
	require.Equal(t, 0, applyCalls, "dry-run must never call the host apply seam")
}

func TestExportChanges_SummaryPrintedOnRealExport(t *testing.T) {
	routeShellOutputToShellExec(t)
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)

	lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }
	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
	}
	ensureExistingVM = func(name string, cfg config.Config) error { return nil }

	out := []byte(" 2 files changed, 5 insertions(+), 1 deletion(-)\n" + untrackedMarker + "\n")
	var calls [][]string
	stubExportRun(t, []byte("diff --git a/foo b/foo\n+bar\n"), out, nil, &calls)

	var buf bytes.Buffer
	err := ExportChanges("sandbox", cfg, "/some/project", ExportOptions{InfoWriter: &buf})
	require.NoError(t, err)
	require.Contains(t, buf.String(), "2 files changed, 5 insertions(+), 1 deletion(-)", "every real export must print a one-line summary")
}

func TestExportChanges_OutputPath(t *testing.T) {
	routeShellOutputToShellExec(t)
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)

	lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }
	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
	}
	ensureExistingVM = func(name string, cfg config.Config) error { return nil }

	out := []byte(" 1 file changed, 1 insertion(+)\n" + untrackedMarker + "\n")
	patchContent := []byte("diff --git a/foo b/foo\n+bar\n")
	var calls [][]string
	stubExportRun(t, patchContent, out, nil, &calls)

	require.NoError(t, os.WriteFile(cfg.PatchFilePath(), []byte("stale patch from an earlier export"), 0o644))
	target := filepath.Join(t.TempDir(), "chosen.patch")

	var buf bytes.Buffer
	err := ExportChanges("sandbox", cfg, "/some/project", ExportOptions{Output: target, InfoWriter: &buf})
	require.NoError(t, err)

	got, readErr := os.ReadFile(target)
	require.NoError(t, readErr)
	require.Equal(t, patchContent, got, "the patch must be written to the chosen -o path")
	_, statErr := os.Stat(cfg.PatchFilePath())
	require.True(t, os.IsNotExist(statErr), "writing with -o must not leave a stale default patch")
	targetInfo, statErr := os.Stat(target)
	require.NoError(t, statErr)
	require.Equal(t, os.FileMode(patchFilePerm), targetInfo.Mode().Perm(), "a new -o patch file must be private")

	buf.Reset()
	err = ExportChanges("sandbox", cfg, "/some/project", ExportOptions{InfoWriter: &buf})
	require.NoError(t, err)
	got, readErr = os.ReadFile(cfg.PatchFilePath())
	require.NoError(t, readErr)
	require.Equal(t, patchContent, got, "an empty -o must leave the patch at the default path")
}

func TestExportChanges_OutputPointingAtDefaultPatchKeepsIt(t *testing.T) {
	routeShellOutputToShellExec(t)
	patchContent := []byte("diff --git a/foo b/foo\n+bar\n")
	cases := map[string]func(t *testing.T, cfg config.Config) string{
		"exact path": func(t *testing.T, cfg config.Config) string { return cfg.PatchFilePath() },
		"output directory does not exist yet": func(t *testing.T, cfg config.Config) string {
			require.NoError(t, os.RemoveAll(cfg.OutputDir()))
			return cfg.PatchFilePath()
		},
		"relative path": func(t *testing.T, cfg config.Config) string {
			t.Chdir(cfg.OutputDir())
			return "./" + filepath.Base(cfg.PatchFilePath())
		},
		"through a symlinked directory": func(t *testing.T, cfg config.Config) string {
			link := filepath.Join(t.TempDir(), "out")
			require.NoError(t, os.Symlink(cfg.OutputDir(), link))
			return filepath.Join(link, filepath.Base(cfg.PatchFilePath()))
		},
		"symlink to the file": func(t *testing.T, cfg config.Config) string {
			link := filepath.Join(t.TempDir(), "chosen.patch")
			require.NoError(t, os.Symlink(cfg.PatchFilePath(), link))
			return link
		},
	}
	for name, outputFor := range cases {
		t.Run(name, func(t *testing.T) {
			restoreExportChangesVars(t)
			cfg := exportTestConfig(t)
			lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }
			runHostGitRevParse = func(projectDir string) ([]byte, error) {
				return []byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
			}
			ensureExistingVM = func(name string, cfg config.Config) error { return nil }
			var calls [][]string
			stubExportRun(t, patchContent, []byte(untrackedMarker+"\n"), nil, &calls)

			target := outputFor(t, cfg)
			var buf bytes.Buffer
			require.NoError(t, ExportChanges("sandbox", cfg, "/some/project", ExportOptions{Output: target, InfoWriter: &buf}))

			got, err := os.ReadFile(target)
			require.NoError(t, err, "a successful export must leave the patch at the -o path")
			require.Equal(t, patchContent, got)
		})
	}
}

func TestExportChanges_OutputPointingAtDefaultPatchReplacesPlantedSymlink(t *testing.T) {
	routeShellOutputToShellExec(t)
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)
	lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }
	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
	}
	ensureExistingVM = func(name string, cfg config.Config) error { return nil }
	patchContent := []byte("diff --git a/foo b/foo\n+bar\n")
	var calls [][]string
	stubExportRun(t, patchContent, []byte(untrackedMarker+"\n"), nil, &calls)

	victim := filepath.Join(t.TempDir(), "victim")
	require.NoError(t, os.WriteFile(victim, []byte("keep me"), 0o644))
	require.NoError(t, os.Symlink(victim, cfg.PatchFilePath()))

	var buf bytes.Buffer
	require.NoError(t, ExportChanges("sandbox", cfg, "/some/project", ExportOptions{Output: cfg.PatchFilePath(), InfoWriter: &buf}))

	kept, err := os.ReadFile(victim)
	require.NoError(t, err)
	require.Equal(t, "keep me", string(kept), "the export must not write through a symlink at the default patch path")
	got, err := os.ReadFile(cfg.PatchFilePath())
	require.NoError(t, err)
	require.Equal(t, patchContent, got)
}

func TestExportChanges_StdoutClean(t *testing.T) {
	routeShellOutputToShellExec(t)
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)

	lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }
	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
	}
	ensureExistingVM = func(name string, cfg config.Config) error { return nil }

	patchContent := []byte("diff --git a/foo b/foo\n@@ -0,0 +1 @@\n+bar\n")

	out := []byte(" 1 file changed, 1 insertion(+)\n" + untrackedMarker + "\n")
	var calls [][]string
	stubExportRun(t, patchContent, out, nil, &calls)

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
	routeShellOutputToShellExec(t)
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)

	lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }
	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
	}
	ensureExistingVM = func(name string, cfg config.Config) error { return nil }

	var calls [][]string
	stubExportRun(t, []byte("diff --git a/foo b/foo\n"), []byte(""), nil, &calls)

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
	require.NotContains(t, diff, "debug.log", "a .gitignore'd file must never appear (--exclude-standard)")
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

	runGit(t, dir, "checkout", "--", "a.txt")
	require.NoError(t, os.Remove(filepath.Join(dir, "newfile.txt")))
	require.Empty(t, runGit(t, dir, "status", "--porcelain"), "tree must be clean before the apply")

	require.NoError(t, applyPatchToHost(dir, []byte(patch+"\n"), false))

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

	applyErr := applyPatchToHost(host, []byte(patch+"\n"), false)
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

func runExportScript(t *testing.T, dir, hostHEAD string) (string, string) {
	t.Helper()
	return runExportScriptWithHidden(t, dir, hostHEAD, "")
}

func runExportScriptWithHidden(t *testing.T, dir, hostHEAD, hidden string) (string, string) {
	t.Helper()
	args := buildExportContainerArgs("/guest/workspace", "/work", hostHEAD, "wanderer", "bubble-testproj-0000000000000000", "bubble-agent", false, false)
	cmd := exec.Command("sh", "-c", args[len(args)-1])
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "HOST_HEAD="+hostHEAD, "NO_UNTRACKED=", "DRY_RUN=")
	cmd.Stdin = strings.NewReader(hidden)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	require.NoError(t, cmd.Run(), stderr.String())
	return stdout.String(), stderr.String()
}

func TestExportScriptLeavesTheAgentsIndexAlone(t *testing.T) {
	skipIfNoGit(t)

	dir := t.TempDir()
	initGitRepo(t, dir)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("base\n"), 0o644))
	runGit(t, dir, "add", "a.txt")
	runGit(t, dir, "commit", "-q", "-m", "base")
	hostHEAD := runGit(t, dir, "rev-parse", "HEAD")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("staged\n"), 0o644))
	runGit(t, dir, "add", "a.txt")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "new.txt"), []byte("untracked\n"), 0o644))
	before := runGit(t, dir, "status", "--porcelain")

	patch, diag := runExportScript(t, dir, hostHEAD)
	require.Contains(t, patch, "+staged")
	require.Contains(t, patch, "new.txt", "untracked files still ride the patch")
	_, untracked := parseExportSummary(diag)
	require.Contains(t, untracked, "new.txt")

	require.Equal(t, before, runGit(t, dir, "status", "--porcelain"), "the staged change and the untracked file must stay as the agent left them")
	leftovers, err := filepath.Glob(filepath.Join(dir, ".git", "bubble-export-index.*"))
	require.NoError(t, err)
	require.Empty(t, leftovers)

	_, _ = runExportScript(t, dir, hostHEAD)
	require.Equal(t, before, runGit(t, dir, "status", "--porcelain"), "a second export must find the same state")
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
	routeShellOutputToShellExec(t)
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)

	lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }
	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
	}
	ensureExistingVM = func(name string, cfg config.Config) error { return nil }
	var calls [][]string
	stubExportRun(t, []byte("diff --git a/foo b/foo\n"), []byte(""), nil, &calls)

	var applyCalls [][]string
	runHostGitApply = func(projectDir string, patch []byte, args ...string) ([]byte, error) {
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
	routeShellOutputToShellExec(t)
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)

	shellExecCalls := 0
	runShellExec = func(name string, args ...string) ([]byte, error) { shellExecCalls++; return nil, nil }

	err := ExportChanges("sandbox", cfg, "/some/project", ExportOptions{Merge: true})
	require.Error(t, err)
	require.Contains(t, err.Error(), "--merge is only valid together with --apply")
	require.Equal(t, 0, shellExecCalls, "the merge-without-apply guard must fire before any container work")
}

func TestEnsureExportOutputDir_TightensOpenMode(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	cfg, err := config.New("bubble-exporttest-1111111111111111")
	require.NoError(t, err)

	require.NoError(t, os.MkdirAll(cfg.OutputDir(), 0o777), "precondition: export output dir exists with the old world-writable mode")
	require.NoError(t, os.Chmod(cfg.OutputDir(), 0o777), "precondition: export output dir exists with the old world-writable mode")

	require.NoError(t, ensureExportOutputDir(cfg))

	info, statErr := os.Stat(cfg.OutputDir())
	require.NoError(t, statErr)
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm(),
		"no container writes the output dir any more, so it must be private to the host user")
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
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm(),
		"the per-name output subdir must be created private to the host user")
}

func TestExportChanges_KeepsOutputDirPrivate(t *testing.T) {
	routeShellOutputToShellExec(t)
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)
	require.NoError(t, os.Chmod(cfg.OutputDir(), 0o777))

	lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }
	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
	}
	ensureExistingVM = func(name string, cfg config.Config) error { return nil }

	out := []byte(" 1 file changed, 1 insertion(+)\n" + untrackedMarker + "\n")
	var calls [][]string
	stubExportRun(t, []byte("diff --git a/foo b/foo\n+bar\n"), out, nil, &calls)

	var buf bytes.Buffer
	require.NoError(t, ExportChanges("sandbox", cfg, "/some/project", ExportOptions{InfoWriter: &buf}))

	info, statErr := os.Stat(cfg.OutputDir())
	require.NoError(t, statErr)
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm())
}

func TestExportChanges_ReplacesPlantedSymlinkWithoutFollowingIt(t *testing.T) {
	routeShellOutputToShellExec(t)
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)

	lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }
	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
	}
	ensureExistingVM = func(name string, cfg config.Config) error { return nil }

	secret := filepath.Join(t.TempDir(), "id_ed25519")
	require.NoError(t, os.WriteFile(secret, []byte("HOST SECRET"), 0o600))
	require.NoError(t, os.Symlink(secret, cfg.PatchFilePath()))

	patchContent := []byte("diff --git a/foo b/foo\n+bar\n")
	var calls [][]string
	stubExportRun(t, patchContent, []byte(untrackedMarker+"\n"), nil, &calls)

	var buf bytes.Buffer
	require.NoError(t, ExportChanges("sandbox", cfg, "/some/project", ExportOptions{InfoWriter: &buf}))

	got, err := os.ReadFile(secret)
	require.NoError(t, err)
	require.Equal(t, "HOST SECRET", string(got), "the symlink target must never be written")

	info, err := os.Lstat(cfg.PatchFilePath())
	require.NoError(t, err)
	require.True(t, info.Mode().IsRegular(), "the planted symlink must be replaced by a regular file")
	require.Equal(t, os.FileMode(patchFilePerm), info.Mode().Perm())
	written, err := os.ReadFile(cfg.PatchFilePath())
	require.NoError(t, err)
	require.Equal(t, patchContent, written)
}

func TestExportChanges_OversizedPatchErrorsWithoutWriting(t *testing.T) {
	routeShellOutputToShellExec(t)
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)

	lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }
	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
	}
	ensureExistingVM = func(name string, cfg config.Config) error { return nil }

	var calls [][]string
	stubExportRun(t, nil, nil, fmt.Errorf("bubble: error: exported patch exceeds %d bytes; refusing to buffer it", maxPatchBytes), &calls)

	err := ExportChanges("sandbox", cfg, "/some/project", ExportOptions{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "exceeds")
	_, statErr := os.Stat(cfg.PatchFilePath())
	require.True(t, os.IsNotExist(statErr))
}

func TestCappedBuffer_FlagsOverflowAndKeepsDraining(t *testing.T) {
	c := &cappedBuffer{limit: 5}
	n, err := c.Write([]byte("abc"))
	require.NoError(t, err)
	require.Equal(t, 3, n)
	n, err = c.Write([]byte("defg"))
	require.NoError(t, err, "overflow must not error the writer, or the subprocess blocks on a full pipe")
	require.Equal(t, 4, n)
	require.True(t, c.exceeded)
	require.Equal(t, "abc", c.buf.String())
}

func TestExportChanges_ApplyUsesTheExportedBytesNotTheFileOnDisk(t *testing.T) {
	routeShellOutputToShellExec(t)
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)

	lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }
	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
	}
	ensureExistingVM = func(name string, cfg config.Config) error { return nil }

	exported := []byte("diff --git a/foo b/foo\n+exported\n")
	var calls [][]string
	stubExportRun(t, exported, []byte(untrackedMarker+"\n"), nil, &calls)

	var applied [][]byte
	var applyArgs [][]string
	runHostGitApply = func(projectDir string, patch []byte, args ...string) ([]byte, error) {
		require.NoError(t, os.WriteFile(cfg.PatchFilePath(), []byte("diff --git a/evil b/evil\n+swapped\n"), 0o600),
			"simulate the file on disk being swapped between the write and the apply")
		applied = append(applied, append([]byte{}, patch...))
		applyArgs = append(applyArgs, append([]string{}, args...))
		return nil, nil
	}

	var callErr error
	captureOutput(t, func() {
		callErr = ExportChanges("sandbox", cfg, "/some/project", ExportOptions{Apply: true})
	})
	require.NoError(t, callErr)
	require.Len(t, applied, 2)
	for i, got := range applied {
		require.Equal(t, exported, got, "git apply must receive the exported bytes, never re-read the patch path")
		for _, a := range applyArgs[i] {
			require.NotEqual(t, cfg.PatchFilePath(), a, "the patch path must not be passed to git apply")
		}
	}
}

func stdinApplyFixture(t *testing.T) (repo string, patch []byte) {
	t.Helper()
	skipIfNoGit(t)
	repo = t.TempDir()
	initGitRepo(t, repo)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.txt"), []byte("base\n"), 0o644))
	runGit(t, repo, "add", "a.txt")
	runGit(t, repo, "commit", "-q", "-m", "base")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.txt"), []byte("changed\n"), 0o644))
	patch = []byte(runGit(t, repo, "diff") + "\n")
	runGit(t, repo, "checkout", "--", "a.txt")
	return repo, patch
}

func TestRunHostGitApply_ReadsPatchFromStdin(t *testing.T) {
	for _, mode := range [][]string{nil, {"--3way"}} {
		repo, patch := stdinApplyFixture(t)

		out, err := runHostGitApply(repo, patch, mode...)
		require.NoError(t, err, "mode %v: %s", mode, out)
		got, err := os.ReadFile(filepath.Join(repo, "a.txt"))
		require.NoError(t, err)
		require.Equal(t, "changed\n", string(got), "mode %v", mode)
	}
}

func TestRunHostGitApply_CheckFromStdinWritesNothingAndRejectsBadPatches(t *testing.T) {
	repo, patch := stdinApplyFixture(t)

	out, err := runHostGitApply(repo, patch, "--check")
	require.NoError(t, err, string(out))
	got, err := os.ReadFile(filepath.Join(repo, "a.txt"))
	require.NoError(t, err)
	require.Equal(t, "base\n", string(got), "--check must not modify the tree")

	_, err = runHostGitApply(repo, []byte("diff --git a/a.txt b/a.txt\n--- a/a.txt\n+++ b/a.txt\n@@ -1 +1 @@\n-nope\n+x\n"), "--check")
	require.Error(t, err, "--check on stdin must reject a patch that does not apply")
}

func TestExportChanges_RefusesSymlinkedOutputDir(t *testing.T) {
	routeShellOutputToShellExec(t)
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)

	lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }
	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
	}
	ensureExistingVM = func(name string, cfg config.Config) error { return nil }

	victim := t.TempDir()
	require.NoError(t, os.Chmod(victim, 0o755))
	require.NoError(t, os.RemoveAll(cfg.OutputDir()))
	require.NoError(t, os.Symlink(victim, cfg.OutputDir()))

	var calls [][]string
	stubExportRun(t, []byte("diff --git a/foo b/foo\n+bar\n"), []byte(untrackedMarker+"\n"), nil, &calls)

	err := ExportChanges("sandbox", cfg, "/some/project", ExportOptions{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "not a plain directory")

	info, statErr := os.Stat(victim)
	require.NoError(t, statErr)
	require.Equal(t, os.FileMode(0o755), info.Mode().Perm(), "the symlink target must not be chmod-ed")
	entries, readErr := os.ReadDir(victim)
	require.NoError(t, readErr)
	require.Empty(t, entries, "nothing may be written into the symlink target")

	require.NoError(t, os.WriteFile(filepath.Join(victim, "changes.patch"), []byte("keep me"), 0o644))
	target := filepath.Join(t.TempDir(), "chosen.patch")
	err = ExportChanges("sandbox", cfg, "/some/project", ExportOptions{Output: target})
	require.Error(t, err, "-o must refuse too, since it removes the stale default patch")
	_, statErr = os.Stat(target)
	require.True(t, os.IsNotExist(statErr), "-o must refuse before writing, so a failed export never leaves a patch behind")
	kept, readErr := os.ReadFile(filepath.Join(victim, "changes.patch"))
	require.NoError(t, readErr)
	require.Equal(t, "keep me", string(kept), "-o must not delete a file through a symlinked output dir")
}

func TestExportChanges_RefusesSymlinkedOutputRoot(t *testing.T) {
	routeShellOutputToShellExec(t)
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)

	lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }
	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
	}
	ensureExistingVM = func(name string, cfg config.Config) error { return nil }

	root := filepath.Dir(cfg.OutputDir())
	victim := t.TempDir()
	require.NoError(t, os.RemoveAll(root))
	require.NoError(t, os.Symlink(victim, root))

	var calls [][]string
	stubExportRun(t, []byte("diff --git a/foo b/foo\n+bar\n"), []byte(untrackedMarker+"\n"), nil, &calls)

	err := ExportChanges("sandbox", cfg, "/some/project", ExportOptions{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "not a plain directory")
	entries, readErr := os.ReadDir(victim)
	require.NoError(t, readErr)
	require.Empty(t, entries, "nothing may be created under a symlinked output root")
}

func TestExportChanges_DryRunAndMissingVMCreateNoOutputDir(t *testing.T) {
	routeShellOutputToShellExec(t)
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)
	require.NoError(t, os.RemoveAll(cfg.OutputDir()))

	lookupHostGit = func(file string) (string, error) { return "/usr/bin/git", nil }
	runHostGitRevParse = func(projectDir string) ([]byte, error) {
		return []byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil
	}

	ensureExistingVM = func(name string, cfg config.Config) error { return errors.New("bubble: error: no sandbox") }
	require.Error(t, ExportChanges("sandbox", cfg, "/some/project", ExportOptions{}))
	_, statErr := os.Stat(cfg.OutputDir())
	require.True(t, os.IsNotExist(statErr), "a failed export with no sandbox must not leave an empty output dir")

	ensureExistingVM = func(name string, cfg config.Config) error { return nil }
	var calls [][]string
	stubExportRun(t, nil, []byte(" 1 file changed\n"+untrackedMarker+"\n"), nil, &calls)
	var buf bytes.Buffer
	require.NoError(t, ExportChanges("sandbox", cfg, "/some/project", ExportOptions{DryRun: true, InfoWriter: &buf}))
	_, statErr = os.Stat(cfg.OutputDir())
	require.True(t, os.IsNotExist(statErr), "a dry-run writes nothing, not even the output dir")
}

func TestExportChanges_RefusesAnUnfinishedCopy(t *testing.T) {
	routeShellOutputToShellExec(t)
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)
	lookupHostGit = func(string) (string, error) { return "/usr/bin/git", nil }
	runHostGitRevParse = func(string) ([]byte, error) { return []byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n"), nil }
	ensureExistingVM = func(string, config.Config) error { return nil }
	var calls [][]string
	stubExportRun(t, nil, nil, nil, &calls)
	stubUnfinishedCopy(t, true)
	runExportContainer = func(string, []byte, ...string) ([]byte, []byte, error) {
		t.Fatal("a partial workspace would export every missing file as a deletion")
		return nil, nil, nil
	}

	require.ErrorContains(t, ExportChanges("sandbox", cfg, "/some/project", ExportOptions{Apply: true}), "did not finish")
}

func TestExportMountsTheWorkspaceWhereSessionsSeeIt(t *testing.T) {
	cfg := config.Config{ContainerdUser: "wanderer", MainRepo: "app"}
	require.Equal(t, "/home/wanderer/bubble/app", exportMountPoint(cfg))
	cfg.MainRepo = ""
	require.Equal(t, "/home/wanderer/bubble", exportMountPoint(cfg))
}
