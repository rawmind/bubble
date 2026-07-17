package cli

import (
	"bytes"
	"os"
	"os/exec"
	"regexp"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"bubble/internal/naming"
)

// sandboxNameRe matches bubble's collision-safe VM name format:
// bubble-<slug>-<16-char sha256 hex digest>.
var sandboxNameRe = regexp.MustCompile(`bubble-[a-z0-9-]+-[0-9a-f]{16}`)

// execRoot runs rootCmd with the given args against a fresh output buffer,
// resetting rootCmd's output/args/flag state afterwards so subtests never
// leak buffer, arg, or parsed-flag state into one another. Cobra's `--help`
// flag in particular is "sticky" on a reused *cobra.Command: once parsed as
// true, it stays true on every later Execute() call against the same
// singleton unless explicitly reset here.
func execRoot(t *testing.T, args []string) (string, error) {
	t.Helper()

	buf := &bytes.Buffer{}
	rootCmd.SetOut(buf)
	rootCmd.SetErr(buf)
	rootCmd.SetArgs(args)
	t.Cleanup(func() {
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
		rootCmd.SetArgs(nil)
		resetHelpFlag(rootCmd)
	})

	err := rootCmd.Execute()
	resetHelpFlag(rootCmd)
	return buf.String(), err
}

// resetHelpFlag clears the parsed state of the auto-added --help flag on
// cmd and every descendant command, recursively.
func resetHelpFlag(cmd *cobra.Command) {
	if f := cmd.Flags().Lookup("help"); f != nil {
		_ = f.Value.Set("false")
		f.Changed = false
	}
	for _, c := range cmd.Commands() {
		resetHelpFlag(c)
	}
}

// TestRootCmd_BareInvocationAndHelpAreIdentical proves D-02/CLI-03's
// no-arg/--help parity at the integration level: `bubble` with no args and
// `bubble --help` must print byte-identical output, including a listing of
// the `shell` subcommand.
func TestRootCmd_BareInvocationAndHelpAreIdentical(t *testing.T) {
	bareOut, bareErr := execRoot(t, nil)
	require.NoError(t, bareErr)

	helpOut, helpErr := execRoot(t, []string{"--help"})
	require.NoError(t, helpErr)

	require.Equal(t, bareOut, helpOut, "bare `bubble` and `bubble --help` must print identical output (D-02, CLI-03)")
	// Cobra's help template renders Long (not Short) as the description
	// body; Short only appears in a parent's "Available Commands" listing.
	require.Contains(t, bareOut, rootCmd.Long)
	require.Contains(t, bareOut, shellCmd.Short, "root help must list the shell subcommand (via its Short text in Available Commands)")
}

// TestShellHelp_DistinctFromRoot proves `bubble shell --help` prints its
// own, independent usage text rather than falling back to root's.
func TestShellHelp_DistinctFromRoot(t *testing.T) {
	out, err := execRoot(t, []string{"shell", "--help"})
	require.NoError(t, err)

	require.Contains(t, out, shellCmd.Long)
	require.NotContains(t, out, rootCmd.Long, "shell --help must not echo root's Long description")
}

// TestShellCmd_RealExecution_PrintsComputedSandboxName exercises `bubble
// shell` against the real environment (skipped if limactl is absent from
// PATH, mirroring 01-01-PLAN.md's integration-test guard). It confirms the
// printed sandbox name is byte-identical to an independently computed
// naming.Name(cwd) call — proving the printed value is the real computed
// name, not a coincidental substring match.
//
// Real execution is opt-in only (BUBBLE_TEST_REAL_VM=1): now that
// shellCmd's RunE calls vm.Ensure, running this test unconditionally
// whenever limactl is on PATH would create and provision a REAL Lima VM
// on the machine running `go test ./...` — unsuitable for routine test
// runs or CI.
func TestShellCmd_RealExecution_PrintsComputedSandboxName(t *testing.T) {
	if os.Getenv("BUBBLE_TEST_REAL_VM") == "" {
		t.Skip("set BUBBLE_TEST_REAL_VM=1 to run this test — bubble shell now provisions a real Lima VM via vm.Ensure, which is unsuitable for routine `go test ./...` runs")
	}
	if _, err := exec.LookPath("limactl"); err != nil {
		t.Skip("limactl not found on PATH; skipping real integration test")
	}

	cwd, err := os.Getwd()
	require.NoError(t, err)

	expectedName, err := naming.Name(cwd)
	require.NoError(t, err)

	out, err := execRoot(t, []string{"shell"})
	require.NoError(t, err)

	match := sandboxNameRe.FindString(out)
	require.NotEmpty(t, match, "expected output to contain a sandbox-name-shaped string, got: %s", out)
	require.Equal(t, expectedName, match, "printed sandbox name must equal an independently computed naming.Name(cwd)")
}
