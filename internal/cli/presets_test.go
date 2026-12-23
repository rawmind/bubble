package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/preset"
)

func TestWritePresetList(t *testing.T) {
	var out bytes.Buffer
	writePresetList(&out, []preset.Listing{
		{Name: "claude-code", From: preset.FromBuiltin, Status: preset.StatusUsed},
		{Name: "tf", From: preset.FromProject, Path: "/p/tf\x1b[31m.yml", Status: preset.StatusRefused, Problem: "select it by path"},
	})
	text := out.String()
	require.Contains(t, text, "NAME")
	require.Contains(t, text, "claude-code")
	require.Regexp(t, `claude-code\s+built-in\s+used\s+-`, text)
	require.Contains(t, text, "Problems:")
	require.Contains(t, text, "  tf (current folder):\n    select it by path\n")
	require.NotContains(t, text, "\x1b", "terminal escapes in a path are removed")
}

func TestWritePresetListWithoutProblems(t *testing.T) {
	var out bytes.Buffer
	writePresetList(&out, []preset.Listing{{Name: "a", From: preset.FromBuiltin, Status: preset.StatusUsed}})
	require.NotContains(t, out.String(), "Problems:")
}

func TestCompletePresetNamesFiltersByPrefix(t *testing.T) {
	dir := t.TempDir()
	orig := preset.UserPresetDir
	t.Cleanup(func() { preset.UserPresetDir = orig })
	preset.UserPresetDir = func() string { return dir }
	require.NoError(t, os.WriteFile(filepath.Join(dir, "aws-dev.yaml"), []byte("name: aws-dev\ninstall: echo hi\n"), 0o600))
	t.Chdir(t.TempDir())

	names, _ := completePresetNames(nil, nil, "aws")
	require.Equal(t, []string{"aws-dev"}, names)
	names, _ = completePresetNames(nil, nil, "")
	require.Contains(t, names, "claude-code")
	require.Contains(t, names, "aws-dev")

	cmd, _, err := rootCmd.Find([]string{"shell"})
	require.NoError(t, err)
	require.NoError(t, cmd.Flags().Set("preset", "claude-code"))
	t.Cleanup(func() { _ = cmd.Flags().Lookup("preset").Value.(interface{ Replace([]string) error }).Replace(nil) })
	names, _ = completePresetNames(cmd, nil, "c")
	require.NotContains(t, names, "claude-code", "a preset already given is not offered again")
	require.Contains(t, names, "cursor-agent")
}

func TestPresetFlagCompletes(t *testing.T) {
	for _, c := range []*struct{ name string }{{"shell"}, {"run"}} {
		cmd, _, err := rootCmd.Find([]string{c.name})
		require.NoError(t, err)
		_, ok := cmd.GetFlagCompletionFunc("preset")
		require.True(t, ok, "%s --preset has completion", c.name)
	}
}

func TestWritePresetListStripsInvisibleCharactersAndKeepsColumns(t *testing.T) {
	var out bytes.Buffer
	writePresetList(&out, []preset.Listing{
		{Name: "a", From: preset.FromUser, Path: "/p/a\u009b31m\u202egpj.yaml\tx\ny", Status: preset.StatusUsed},
	})
	text := out.String()
	require.NotContains(t, text, "\u009b")
	require.NotContains(t, text, "\u202e")
	lines := bytes.Split(bytes.TrimSpace(out.Bytes()), []byte("\n"))
	require.Len(t, lines, 2, "a tab or newline in a name cannot add rows")
}

func TestWritePresetListProblemLines(t *testing.T) {
	var out bytes.Buffer
	writePresetList(&out, []preset.Listing{
		{Name: "bad", From: preset.FromUser, Path: "/p/bad.yaml", Status: preset.StatusInvalid, Problem: "bubble: error: preset \"bad\" is invalid:\n  - first\n  - second"},
	})
	text := out.String()
	require.NotContains(t, text, "bubble: error:")
	require.Contains(t, text, "  bad (user):\n    preset \"bad\" is invalid:\n    - first\n    - second\n")
}

func TestPresetsLsCommand(t *testing.T) {
	orig := listPresets
	t.Cleanup(func() { listPresets = orig })
	listPresets = func(string) []preset.Listing {
		return []preset.Listing{{Name: "zz", From: preset.FromBuiltin, Status: preset.StatusUsed}}
	}
	for _, args := range [][]string{{"presets", "ls"}, {"presets", "list"}} {
		var out bytes.Buffer
		rootCmd.SetOut(&out)
		rootCmd.SetArgs(args)
		require.NoError(t, rootCmd.Execute())
		require.Contains(t, out.String(), "zz")
	}
	rootCmd.SetOut(nil)
	rootCmd.SetArgs([]string{"presets", "bogus"})
	require.Error(t, rootCmd.Execute(), "an unknown subcommand is an error")
	rootCmd.SetArgs(nil)
}
