package vm

import (
	"errors"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/export"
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
	t.Cleanup(func() { runHostGitRevParse = origRevParse })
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
	origRevParse := runHostGitRevParse
	origEnsureExisting := ensureExistingVM
	origShellExec := runShellExec
	origRunBuildImage := runBuildImage
	t.Cleanup(func() {
		runHostGitRevParse = origRevParse
		ensureExistingVM = origEnsureExisting
		runShellExec = origShellExec
		runBuildImage = origRunBuildImage
	})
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

func TestExportChanges_EnsureExistingFailureReturnsImmediately(t *testing.T) {
	routeShellOutputToShellExec(t)
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)

	wantErr := errors.New("bubble: error: no sandbox found for this project")
	ensureExistingVM = func(name string, cfg config.Config) error { return wantErr }

	shellExecCalls := 0
	runShellExec = func(name string, args ...string) ([]byte, error) { shellExecCalls++; return nil, nil }
	revParseCalls := 0
	runHostGitRevParse = func(projectDir string) ([]byte, error) { revParseCalls++; return nil, nil }

	err := ExportChanges("sandbox", cfg, "/some/project", export.Options{})
	require.ErrorIs(t, err, wantErr)
	require.Equal(t, 0, shellExecCalls)
	require.Equal(t, 0, revParseCalls)
}

func TestExportChanges_MergeWithoutApplyErrors(t *testing.T) {
	routeShellOutputToShellExec(t)
	restoreExportChangesVars(t)
	cfg := exportTestConfig(t)

	shellExecCalls := 0
	runShellExec = func(name string, args ...string) ([]byte, error) { shellExecCalls++; return nil, nil }

	err := ExportChanges("sandbox", cfg, "/some/project", export.Options{Merge: true})
	require.Error(t, err)
	require.Contains(t, err.Error(), "--merge is only valid together with --apply")
	require.Equal(t, 0, shellExecCalls, "the merge-without-apply guard must fire before any container work")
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
