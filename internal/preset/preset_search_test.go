package preset

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func withPresetDir(t *testing.T) (string, *bytes.Buffer) {
	t.Helper()
	dir := t.TempDir()
	origDir, origWarn := UserPresetDir, WarningWriter
	t.Cleanup(func() { UserPresetDir, WarningWriter = origDir, origWarn })
	UserPresetDir = func() string { return dir }
	var warnings bytes.Buffer
	WarningWriter = &warnings
	return dir, &warnings
}

func writePreset(t *testing.T, dir, file, name string) string {
	t.Helper()
	p := filepath.Join(dir, file)
	require.NoError(t, os.WriteFile(p, []byte("name: "+name+"\ninstall: echo hi\n"), 0o600))
	return p
}

func TestResolve_SearchesTheCurrentFolderThenTheUserPresetFolder(t *testing.T) {
	userDir, warnings := withPresetDir(t)
	cwd := t.TempDir()
	inUser := writePreset(t, userDir, "terraform-aws.yaml", "terraform-aws")

	for _, arg := range []string{"terraform-aws", "terraform-aws.yaml"} {
		got, err := Resolve(cwd, []string{arg})
		require.NoError(t, err)
		require.Equal(t, inUser, got[0].SourceRef(), "%q is found in the user preset folder", arg)
	}
	require.Empty(t, warnings.String())

	inCwd := writePreset(t, cwd, "terraform-aws.yaml", "terraform-aws")
	got, err := Resolve(cwd, []string{"terraform-aws"})
	require.NoError(t, err)
	require.Equal(t, inCwd, got[0].SourceRef(), "the current folder comes first")
	require.Contains(t, warnings.String(), "bubble: warning:")
	require.Contains(t, warnings.String(), inCwd)
	require.Contains(t, warnings.String(), inUser, "the warning names the file it skipped")
}

func TestResolve_FindsYmlFiles(t *testing.T) {
	userDir, warnings := withPresetDir(t)
	p := writePreset(t, userDir, "go.yml", "go")
	got, err := Resolve(t.TempDir(), []string{"go"})
	require.NoError(t, err)
	require.Equal(t, p, got[0].SourceRef())
	require.Empty(t, warnings.String())
}

func TestResolve_RefusesACurrentFolderFileThatHidesABuiltin(t *testing.T) {
	_, warnings := withPresetDir(t)
	cwd := t.TempDir()
	local := writePreset(t, cwd, "claude-code.yaml", "claude-code")
	for _, arg := range []string{"claude-code", "claude-code.yaml", "claude-code.YAML"} {
		_, err := Resolve(cwd, []string{arg})
		require.Error(t, err, arg)
		require.Contains(t, err.Error(), "may not replace a built-in")
		require.Contains(t, strings.ToLower(err.Error()), "./claude-code.yaml", "the error says how to choose the file on purpose")
	}
	got, err := Resolve(cwd, []string{"./claude-code.yaml"})
	require.NoError(t, err, "an explicit path still selects the file")
	require.Equal(t, local, got[0].SourceRef())
	require.Empty(t, warnings.String())
}

func TestResolve_AUserPresetMayReplaceABuiltinWithAWarning(t *testing.T) {
	userDir, warnings := withPresetDir(t)
	mine := writePreset(t, userDir, "claude-code.yaml", "claude-code")
	got, err := Resolve(t.TempDir(), []string{"claude-code"})
	require.NoError(t, err)
	require.Equal(t, mine, got[0].SourceRef())
	require.Contains(t, warnings.String(), mine)
	require.Contains(t, warnings.String(), `the built-in "claude-code"`)
}

func TestResolve_ABuiltinWithNoFileGivesNoWarning(t *testing.T) {
	_, warnings := withPresetDir(t)
	got, err := Resolve(t.TempDir(), []string{"claude-code"})
	require.NoError(t, err)
	require.Equal(t, "claude-code", got[0].SourceRef())
	require.Empty(t, warnings.String())
}

func TestResolve_AllThreePlaces(t *testing.T) {
	userDir, warnings := withPresetDir(t)
	cwd := t.TempDir()
	writePreset(t, userDir, "cursor-agent.yaml", "cursor-agent")
	writePreset(t, cwd, "cursor-agent.yaml", "cursor-agent")
	_, err := Resolve(cwd, []string{"cursor-agent"})
	require.ErrorContains(t, err, "may not replace a built-in", "the current folder is checked first and refused")
	require.Empty(t, warnings.String())
}

func TestResolve_AFileSelectedByNameMustDeclareThatName(t *testing.T) {
	userDir, _ := withPresetDir(t)
	p := writePreset(t, userDir, "other.yaml", "claude-code")
	_, err := Resolve(t.TempDir(), []string{"other"})
	require.Error(t, err)
	require.Contains(t, err.Error(), p)
	require.Contains(t, err.Error(), `declares name "claude-code"`)
}

func TestResolve_PathsAreNotSearched(t *testing.T) {
	userDir, _ := withPresetDir(t)
	writePreset(t, userDir, "x.yaml", "x")
	_, err := Resolve(t.TempDir(), []string{"./x.yaml"})
	require.Error(t, err, "an explicit path means exactly that file")
}

func TestResolve_ASearchedFileGoesThroughTheSameValidator(t *testing.T) {
	userDir, _ := withPresetDir(t)
	require.NoError(t, os.WriteFile(filepath.Join(userDir, "evil.yaml"),
		[]byte("name: evil\nmounts:\n  - path: .x/$(id)\n    kind: dir\n    mode: \"0700\"\n"), 0o600))
	_, err := Resolve(t.TempDir(), []string{"evil"})
	require.ErrorContains(t, err, "$(id)")
}

func TestResolve_UnknownNameNamesWhereItLooked(t *testing.T) {
	userDir, _ := withPresetDir(t)
	_, err := Resolve(t.TempDir(), []string{"nope"})
	require.ErrorContains(t, err, `"`+userDir+`"`)
	require.ErrorContains(t, err, "current folder")

	UserPresetDir = func() string { return "" }
	_, err = Resolve(t.TempDir(), []string{"nope"})
	require.ErrorContains(t, err, "no preset file of that name in the current folder, and no built-in")
}

func TestResolve_RunningFromTheUserPresetFolderDoesNotWarnTwice(t *testing.T) {
	userDir, warnings := withPresetDir(t)
	p := writePreset(t, userDir, "mine.yaml", "mine")
	got, err := Resolve(userDir, []string{"mine"})
	require.NoError(t, err)
	require.Equal(t, p, got[0].SourceRef())
	require.Empty(t, warnings.String())
}

func TestResolve_ACandidateThatIsNotARegularFileStops(t *testing.T) {
	userDir, _ := withPresetDir(t)
	writePreset(t, userDir, "go.yaml", "go")

	cwd := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(cwd, "go.yaml"), 0o755))
	_, err := Resolve(cwd, []string{"go"})
	require.ErrorContains(t, err, "not a regular file", "a folder is not skipped in silence")

	cwd = t.TempDir()
	require.NoError(t, os.Symlink(filepath.Join(cwd, "missing"), filepath.Join(cwd, "go.yaml")))
	_, err = Resolve(cwd, []string{"go"})
	require.ErrorContains(t, err, "broken link", "a dangling link is not skipped in silence")
}

func TestResolve_BothYamlAndYmlInOneFolderIsAmbiguous(t *testing.T) {
	userDir, _ := withPresetDir(t)
	writePreset(t, userDir, "go.yaml", "go")
	writePreset(t, userDir, "go.yml", "go")
	_, err := Resolve(t.TempDir(), []string{"go"})
	require.ErrorContains(t, err, "name the one you mean by path")
	got, err := Resolve(t.TempDir(), []string{"go.yml"})
	require.NoError(t, err, "naming the extension picks one")
	require.True(t, strings.HasSuffix(got[0].SourceRef(), "go.yml"))
}

func TestResolve_ASymlinkedUserPresetIsFollowed(t *testing.T) {
	userDir, _ := withPresetDir(t)
	target := writePreset(t, t.TempDir(), "real.yaml", "linked")
	require.NoError(t, os.Symlink(target, filepath.Join(userDir, "linked.yaml")))
	got, err := Resolve(t.TempDir(), []string{"linked"})
	require.NoError(t, err)
	require.Equal(t, filepath.Join(userDir, "linked.yaml"), got[0].SourceRef())
}

func TestResolve_AUserPresetFolderWithACommaIsRefused(t *testing.T) {
	_, _ = withPresetDir(t)
	dir := filepath.Join(t.TempDir(), "a,b")
	require.NoError(t, os.Mkdir(dir, 0o755))
	UserPresetDir = func() string { return dir }
	writePreset(t, dir, "x.yaml", "x")
	_, err := Resolve(t.TempDir(), []string{"x"})
	require.ErrorContains(t, err, "contains a comma")
}

func TestIsSearchForm(t *testing.T) {
	for _, arg := range []string{"claude-code", "terraform-aws.yaml", "go.yml"} {
		require.True(t, IsSearchForm(arg), arg)
	}
	for _, arg := range []string{"./x.yaml", "a/b.yaml", "/abs/x.yaml", ".", ".."} {
		require.False(t, IsSearchForm(arg), arg)
	}
}
