package cli

import (
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/vm"
)

func resetExportFlags() {
	exportApply = false
	exportDryRun = false
	exportMerge = false
	exportNoUntracked = false
	exportOutput = ""
	exportStdout = false
	for _, name := range []string{"apply", "dry-run", "merge", "no-untracked", "output", "stdout"} {
		if f := exportCmd.Flags().Lookup(name); f != nil {
			_ = f.Value.Set(f.DefValue)
			f.Changed = false
		}
	}
}

func swapExportSeams(t *testing.T) *struct {
	called bool
	opts   vm.ExportOptions
} {
	t.Helper()

	origPreflight, origNewConfig, origExport := checkPreflight, newConfig, exportChanges
	t.Cleanup(func() {
		checkPreflight, newConfig, exportChanges = origPreflight, origNewConfig, origExport
		resetExportFlags()
	})

	t.Setenv("HOME", t.TempDir())

	checkPreflight = func() error { return nil }
	newConfig = config.New

	capture := &struct {
		called bool
		opts   vm.ExportOptions
	}{}
	exportChanges = func(name string, cfg config.Config, projectDir string, opts vm.ExportOptions) error {
		capture.called = true
		capture.opts = opts
		return nil
	}

	return capture
}

func TestExportCmd_RegisteredOnRoot(t *testing.T) {
	var found bool
	for _, c := range rootCmd.Commands() {
		if c.Name() == "export" {
			found = true
			break
		}
	}
	require.True(t, found, "export command must be registered on rootCmd")
}

func TestExportFlagComposition_DryRunPlusApply(t *testing.T) {
	capture := swapExportSeams(t)

	_, err := execRoot(t, []string{"export", "--dry-run", "--apply"})
	require.Error(t, err, "--dry-run + --apply must be rejected (D-13)")
	require.False(t, capture.called, "a rejected composition must never dispatch to exportChanges")
}

func TestExportFlagComposition_ApplyPlusOutput(t *testing.T) {
	capture := swapExportSeams(t)

	_, err := execRoot(t, []string{"export", "--apply", "-o", "out.patch"})
	require.Error(t, err, "--apply is terminal and cannot be combined with -o/--output (D-13)")
	require.False(t, capture.called, "a rejected composition must never dispatch to exportChanges")
}

func TestExportFlagComposition_ApplyPlusStdout(t *testing.T) {
	capture := swapExportSeams(t)

	_, err := execRoot(t, []string{"export", "--apply", "--stdout"})
	require.Error(t, err, "--apply is terminal and cannot be combined with --stdout (D-13)")
	require.False(t, capture.called, "a rejected composition must never dispatch to exportChanges")
}

func TestExportFlagComposition_MergeWithoutApply(t *testing.T) {
	capture := swapExportSeams(t)

	_, err := execRoot(t, []string{"export", "--merge"})
	require.Error(t, err, "--merge is only valid together with --apply (D-06b/D-13)")
	require.False(t, capture.called, "a rejected composition must never dispatch to exportChanges")
}

func TestExportFlagComposition_OutputPlusStdout(t *testing.T) {
	capture := swapExportSeams(t)

	_, err := execRoot(t, []string{"export", "-o", "out.patch", "--stdout"})
	require.Error(t, err, "-o/--output and --stdout cannot be combined (D-13)")
	require.False(t, capture.called, "a rejected composition must never dispatch to exportChanges")
}

func TestExport_ValidApplyDispatches(t *testing.T) {
	capture := swapExportSeams(t)

	_, err := execRoot(t, []string{"export", "--apply"})
	require.NoError(t, err, "--apply alone is a valid composition")
	require.True(t, capture.called, "a valid --apply must dispatch to exportChanges")
	require.True(t, capture.opts.Apply, "the dispatched ExportOptions must carry Apply=true")
}

func TestExport_UnknownFlagRejected(t *testing.T) {
	_, err := execRoot(t, []string{"export", "--nope"})
	require.Error(t, err, "an unknown flag must be rejected by cobra — no passthrough (D-06)")
}
