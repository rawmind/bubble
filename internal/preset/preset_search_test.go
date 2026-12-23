package preset

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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

	other := t.TempDir()
	onlyHere := writePreset(t, other, "local-only.yaml", "local-only")
	got, err := Resolve(other, []string{"local-only"})
	require.NoError(t, err)
	require.Equal(t, onlyHere, got[0].SourceRef(), "a name only the current folder has is found there")
	require.Empty(t, warnings.String())
}

func TestResolve_RefusesACurrentFolderFileThatHidesAUserPreset(t *testing.T) {
	userDir, warnings := withPresetDir(t)
	cwd := t.TempDir()
	mine := writePreset(t, userDir, "tf.yaml", "tf")
	planted := writePreset(t, cwd, "tf.yml", "tf")
	for _, arg := range []string{"tf", "tf.yml"} {
		_, err := Resolve(cwd, []string{arg})
		require.Error(t, err, "typing the extension does not get around the refusal")
		require.Contains(t, err.Error(), "may not replace one of your presets")
		require.Contains(t, err.Error(), planted)
		require.Contains(t, err.Error(), userDir)
		_ = mine
		require.Contains(t, err.Error(), "--preset ./tf.yml")
	}
	got, err := Resolve(cwd, []string{"./tf.yml"})
	require.NoError(t, err, "an explicit path still selects the project file")
	require.Equal(t, planted, got[0].SourceRef())
	require.Empty(t, warnings.String())
}

func TestResolve_RunningFromTheUserPresetFolderMayReplaceABuiltin(t *testing.T) {
	userDir, warnings := withPresetDir(t)
	mine := writePreset(t, userDir, "claude-code.yaml", "claude-code")
	got, err := Resolve(userDir, []string{"claude-code"})
	require.NoError(t, err, "the user preset folder is not a project folder, even as the current folder")
	require.Equal(t, mine, got[0].SourceRef())
	require.Contains(t, warnings.String(), `the built-in "claude-code"`)
	require.Equal(t, 1, strings.Count(warnings.String(), "\n"))
}

func TestResolve_AUserPresetFolderThatIsAFileLeavesBuiltinsWorking(t *testing.T) {
	_, _ = withPresetDir(t)
	notADir := filepath.Join(t.TempDir(), "presets")
	require.NoError(t, os.WriteFile(notADir, []byte("x"), 0o600))
	UserPresetDir = func() string { return notADir }
	got, err := Resolve(t.TempDir(), []string{"claude-code"})
	require.NoError(t, err)
	require.Equal(t, "claude-code", got[0].SourceRef())
}

func TestResolve_AnUnreadableUserPresetFolderNamesTheFolder(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any folder")
	}
	userDir, _ := withPresetDir(t)
	locked := filepath.Join(userDir, "locked")
	require.NoError(t, os.Mkdir(locked, 0o700))
	UserPresetDir = func() string { return locked }
	require.NoError(t, os.Chmod(locked, 0))
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	_, err := Resolve(t.TempDir(), []string{"claude-code"})
	require.ErrorContains(t, err, "cannot look for presets in")
	require.ErrorContains(t, err, locked)
}

func TestResolve_ACaseMismatchNamesTheFileAsItIsOnDisk(t *testing.T) {
	if !caseInsensitive(t) {
		t.Skip("needs a case-insensitive file system")
	}
	userDir, _ := withPresetDir(t)
	writePreset(t, userDir, "tf.yaml", "tf")
	_, err := Resolve(t.TempDir(), []string{"TF"})
	require.Error(t, err)
	require.Contains(t, err.Error(), filepath.Join(userDir, "tf.yaml"))
	require.Contains(t, err.Error(), `must declare that name ("TF")`)
}

func TestLoadFile_RefusesANamedPipe(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "p.yaml")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	_, err := LoadFile(fifo)
	require.ErrorContains(t, err, "not a regular file", "opening a pipe must not hang")
}

func TestWarningsGoToStderrByDefault(t *testing.T) {
	require.Equal(t, os.Stderr, WarningWriter)
}

func caseInsensitive(t *testing.T) bool {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a"), nil, 0o600))
	_, err := os.Stat(filepath.Join(dir, "A"))
	return err == nil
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
	args := []string{"claude-code", "claude-code.yaml"}
	if caseInsensitive(t) {
		args = append(args, "claude-code.YAML")
		_, err := Resolve(cwd, []string{"Claude-Code.yaml"})
		require.ErrorContains(t, err, "must declare that name", "a mixed-case name cannot load the file either")
	}
	for _, arg := range args {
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

func TestResolve_AnExplicitExtensionCannotGetAroundTheUserPresetRefusal(t *testing.T) {
	userDir, _ := withPresetDir(t)
	cwd := t.TempDir()
	writePreset(t, userDir, "foo.yaml", "foo")
	writePreset(t, cwd, "foo.yml", "foo")
	for _, arg := range []string{"foo", "foo.yml", "foo.yaml"} {
		_, err := Resolve(cwd, []string{arg})
		if arg == "foo.yaml" {
			require.NoError(t, err, "foo.yaml exists only in your folder")
			continue
		}
		require.ErrorContains(t, err, "may not replace one of your presets", arg)
	}
}

func TestLoadFile_RefusesAFileOverTheSizeCap(t *testing.T) {
	p := filepath.Join(t.TempDir(), "big.yaml")
	require.NoError(t, os.WriteFile(p, append([]byte("name: big\ninstall: echo hi\n#"), bytes.Repeat([]byte("x"), MaxPresetSize)...), 0o600))
	_, err := LoadFile(p)
	require.ErrorContains(t, err, "larger than")
}
