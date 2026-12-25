package vm

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
)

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
