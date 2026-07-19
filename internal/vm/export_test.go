package vm

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestBuildExportContainerArgs_NeverIncludesInteractiveTTYFlag proves the
// export container run never includes the "-it" interactive-TTY flag
// buildContainerRunArgs uses for the interactive `bubble shell` path (D-00
// — this container run is fully non-interactive).
func TestBuildExportContainerArgs_NeverIncludesInteractiveTTYFlag(t *testing.T) {
	args := buildExportContainerArgs("/home/wanderer/workspace", "/home/wanderer/output", "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef")

	for _, a := range args {
		require.NotEqual(t, "-it", a)
	}
}

// TestBuildExportContainerArgs_NeverIncludesCredentialMounts proves the
// export container run mounts none of buildContainerRunArgs's three
// credential bind-mount pairs — git diff needs no Claude Code credentials.
func TestBuildExportContainerArgs_NeverIncludesCredentialMounts(t *testing.T) {
	args := buildExportContainerArgs("/home/wanderer/workspace", "/home/wanderer/output", "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef")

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
	args := buildExportContainerArgs("/guest/workspace", "/guest/output", hostHEAD)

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
		if args[i] == "-v" && args[i+1] == "/guest/workspace:/bubble" {
			found = true
		}
	}
	require.True(t, found, "expected -v immediately followed by /guest/workspace:/bubble")

	found = false
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "-v" && args[i+1] == "/guest/output:/export" {
			found = true
		}
	}
	require.True(t, found, "expected -v immediately followed by /guest/output:/export")

	require.GreaterOrEqual(t, len(args), 3)
	require.Equal(t, []string{"sh", "-c"}, args[len(args)-3:len(args)-1])

	script := args[len(args)-1]
	require.Contains(t, script, "git diff --binary HEAD")
	require.Contains(t, script, headMismatchMarker)
	require.Contains(t, script, "git ls-files --others --exclude-standard")
}

// TestBuildExportContainerArgs_ScriptNeverContainsLiteralHostHEAD proves
// hostHEAD flows into the container exclusively via the -e argv element —
// the embedded script text itself never contains the literal hostHEAD
// value, only the $HOST_HEAD shell variable reference (Pattern 2, T-04-04).
func TestBuildExportContainerArgs_ScriptNeverContainsLiteralHostHEAD(t *testing.T) {
	hostHEAD := "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
	args := buildExportContainerArgs("/guest/workspace", "/guest/output", hostHEAD)

	script := args[len(args)-1]
	require.NotContains(t, script, hostHEAD)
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
