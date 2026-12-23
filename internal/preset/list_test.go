package preset

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func rowsFor(rows []Listing, name string) []Listing {
	var out []Listing
	for _, r := range rows {
		if r.Name == name {
			out = append(out, r)
		}
	}
	return out
}

func TestList_BuiltinsAreUsedWhenNothingHidesThem(t *testing.T) {
	_, _ = withPresetDir(t)
	rows := List(t.TempDir())
	for _, name := range BuiltinNames() {
		got := rowsFor(rows, name)
		require.Len(t, got, 1, name)
		require.Equal(t, Listing{Name: name, From: FromBuiltin, Status: StatusUsed}, got[0])
	}
}

func TestList_UserPresetsAndOverrides(t *testing.T) {
	userDir, _ := withPresetDir(t)
	tf := writePreset(t, userDir, "tf.yaml", "tf")
	mine := writePreset(t, userDir, "claude-code.yaml", "claude-code")
	rows := List(t.TempDir())
	require.Equal(t, []Listing{{Name: "tf", From: FromUser, Path: tf, Status: StatusUsed}}, rowsFor(rows, "tf"))
	require.Equal(t, []Listing{
		{Name: "claude-code", From: FromUser, Path: mine, Status: StatusUsed},
		{Name: "claude-code", From: FromBuiltin, Status: StatusHidden},
	}, rowsFor(rows, "claude-code"), "your preset replaces the built-in")
}

func TestList_ProjectPresets(t *testing.T) {
	userDir, _ := withPresetDir(t)
	cwd := t.TempDir()
	only := writePreset(t, cwd, "local.yaml", "local")
	planted := writePreset(t, cwd, "tf.yml", "tf")
	mine := writePreset(t, userDir, "tf.yaml", "tf")
	hidesBuiltin := writePreset(t, cwd, "cursor-agent.yaml", "cursor-agent")
	rows := List(cwd)

	require.Equal(t, []Listing{{Name: "local", From: FromProject, Path: only, Status: StatusUsed}}, rowsFor(rows, "local"))

	got := rowsFor(rows, "tf")
	require.Len(t, got, 2)
	require.Equal(t, StatusRefused, got[0].Status)
	require.Equal(t, planted, got[0].Path)
	require.Contains(t, got[0].Problem, "select it by path")
	require.Equal(t, Listing{Name: "tf", From: FromUser, Path: mine, Status: StatusBlocked}, got[1])

	got = rowsFor(rows, "cursor-agent")
	require.Len(t, got, 2)
	require.Equal(t, StatusRefused, got[0].Status)
	require.Equal(t, hidesBuiltin, got[0].Path)
	require.Equal(t, Listing{Name: "cursor-agent", From: FromBuiltin, Status: StatusBlocked}, got[1])
}

func TestList_LeavesOutProjectFilesThatAreNotPresets(t *testing.T) {
	_, _ = withPresetDir(t)
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "docker-compose.yaml"), []byte("services:\n  db:\n    image: postgres\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "broken.yaml"), []byte(":::"), 0o600))
	writePreset(t, cwd, ".hidden.yaml", "hidden")
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "notes.txt"), []byte("name: x\n"), 0o600))
	rows := List(cwd)
	for _, name := range []string{"docker-compose", "broken", ".hidden", "notes"} {
		require.Empty(t, rowsFor(rows, name), name)
	}
}

func TestList_InvalidUserPresets(t *testing.T) {
	userDir, _ := withPresetDir(t)
	require.NoError(t, os.WriteFile(filepath.Join(userDir, "bad.yaml"), []byte("name: bad\nnope: 1\n"), 0o600))
	writePreset(t, userDir, "wrong.yaml", "other")
	writePreset(t, userDir, "claude-code.yaml", "not-claude")
	require.NoError(t, os.Symlink(filepath.Join(userDir, "missing"), filepath.Join(userDir, "dangling.yaml")))
	rows := List(t.TempDir())

	got := rowsFor(rows, "bad")
	require.Len(t, got, 1)
	require.Equal(t, StatusInvalid, got[0].Status)
	require.Contains(t, got[0].Problem, "nope")

	got = rowsFor(rows, "wrong")
	require.Equal(t, StatusInvalid, got[0].Status)
	require.Contains(t, got[0].Problem, "declares name other")

	got = rowsFor(rows, "claude-code")
	require.Len(t, got, 2)
	require.Equal(t, StatusInvalid, got[0].Status)
	require.Equal(t, Listing{Name: "claude-code", From: FromBuiltin, Status: StatusBlocked}, got[1], "an invalid file that comes first blocks the built-in")

	got = rowsFor(rows, "dangling")
	require.Len(t, got, 1)
	require.Equal(t, StatusInvalid, got[0].Status)
	require.Contains(t, got[0].Problem, "broken link")
}

func TestList_FromTheUserPresetFolderHasNoProjectRows(t *testing.T) {
	userDir, _ := withPresetDir(t)
	mine := writePreset(t, userDir, "claude-code.yaml", "claude-code")
	got := rowsFor(List(userDir), "claude-code")
	require.Equal(t, []Listing{
		{Name: "claude-code", From: FromUser, Path: mine, Status: StatusUsed},
		{Name: "claude-code", From: FromBuiltin, Status: StatusHidden},
	}, got)
}

func TestList_AgreesWithResolve(t *testing.T) {
	userDir, _ := withPresetDir(t)
	cwd := t.TempDir()
	writePreset(t, userDir, "a.yaml", "a")
	writePreset(t, cwd, "a.yml", "a")
	writePreset(t, userDir, "b.yaml", "b")
	writePreset(t, cwd, "c.yaml", "c")
	writePreset(t, userDir, "claude-code.yaml", "claude-code")
	writePreset(t, userDir, "d.yaml", "not-d")
	writePreset(t, userDir, "e.yaml", "e")
	writePreset(t, cwd, "e.yml", "e")
	writePreset(t, cwd, "f.yaml", "f")
	writePreset(t, cwd, "f.yml", "f")
	writePreset(t, userDir, "f.yaml", "f")
	for _, r := range List(cwd) {
		got, err := Resolve(cwd, []string{r.Name})
		switch r.Status {
		case StatusUsed:
			require.NoError(t, err, r.Name)
			want := r.Path
			if r.From == FromBuiltin {
				want = r.Name
			}
			require.Equal(t, want, got[0].SourceRef(), r.Name)
		case StatusRefused, StatusInvalid, StatusBlocked:
			if r.Status != StatusBlocked || rowsFor(List(cwd), r.Name)[0].Status != StatusUsed {
				require.Error(t, err, r.Name)
			}
		case StatusHidden:
			require.NoError(t, err, r.Name)
			require.NotEqual(t, r.Path, got[0].SourceRef(), "a hidden row is not what --preset selects")
		}
	}
}

func TestCompletionNames(t *testing.T) {
	userDir, _ := withPresetDir(t)
	cwd := t.TempDir()
	writePreset(t, userDir, "zz.yaml", "zz")
	writePreset(t, userDir, "claude-code.yaml", "claude-code")
	writePreset(t, cwd, "zz.yml", "zz")
	writePreset(t, userDir, "bad.yaml", "other")
	names := CompletionNames(cwd)
	require.Contains(t, names, "claude-code")
	require.Contains(t, names, "cursor-agent")
	require.NotContains(t, names, "zz", "a name --preset refuses is not offered")
	require.NotContains(t, names, "bad")
	seen := map[string]bool{}
	for _, n := range names {
		require.False(t, seen[n], "names are unique")
		seen[n] = true
	}
}

func TestList_ACommaInTheFolderPathMakesTheRowInvalid(t *testing.T) {
	_, _ = withPresetDir(t)
	cwd := filepath.Join(t.TempDir(), "proj,v2")
	require.NoError(t, os.Mkdir(cwd, 0o755))
	writePreset(t, cwd, "local.yaml", "local")
	got := rowsFor(List(cwd), "local")
	require.Len(t, got, 1)
	require.Equal(t, StatusInvalid, got[0].Status, "--preset local refuses a path with a comma")
	require.Contains(t, got[0].Problem, "comma")
	_, err := Resolve(cwd, []string{"local"})
	require.Error(t, err)
}

func TestList_AHugeFileWithABuiltinsNameIsNotReadInFull(t *testing.T) {
	_, _ = withPresetDir(t)
	cwd := t.TempDir()
	f, err := os.Create(filepath.Join(cwd, "claude-code.yaml"))
	require.NoError(t, err)
	require.NoError(t, f.Truncate(1<<30))
	require.NoError(t, f.Close())
	got := rowsFor(List(cwd), "claude-code")
	require.Len(t, got, 2)
	require.Equal(t, StatusRefused, got[0].Status)
	require.Equal(t, StatusBlocked, got[1].Status)
}

func TestList_NamesAreTheLowerCaseFileNames(t *testing.T) {
	if !caseInsensitive(t) {
		t.Skip("needs a case-insensitive file system")
	}
	userDir, _ := withPresetDir(t)
	p := writePreset(t, userDir, "Tool.yaml", "tool")
	got := rowsFor(List(t.TempDir()), "tool")
	require.Equal(t, []Listing{{Name: "tool", From: FromUser, Path: p, Status: StatusUsed}}, got)
	require.Contains(t, CompletionNames(t.TempDir()), "tool")
}

func TestList_AnAmbiguousProjectNameKeepsItsRealProblem(t *testing.T) {
	userDir, _ := withPresetDir(t)
	cwd := t.TempDir()
	writePreset(t, cwd, "x.yaml", "x")
	writePreset(t, cwd, "x.yml", "x")
	writePreset(t, userDir, "x.yaml", "x")
	got := rowsFor(List(cwd), "x")
	require.Len(t, got, 2)
	require.Equal(t, StatusInvalid, got[0].Status)
	require.Contains(t, got[0].Problem, "both")
	require.Equal(t, StatusBlocked, got[1].Status)
	_, err := Resolve(cwd, []string{"x"})
	require.ErrorContains(t, err, "both")
}

func TestList_ManyPresetsStayFast(t *testing.T) {
	_, _ = withPresetDir(t)
	cwd := t.TempDir()
	for i := 0; i < 2000; i++ {
		writePreset(t, cwd, "p"+strconv.Itoa(i)+".yaml", "p"+strconv.Itoa(i))
	}
	start := time.Now()
	rows := List(cwd)
	require.Len(t, rows, 2000+len(BuiltinNames()))
	require.Less(t, time.Since(start), 3*time.Second, "each folder is read once, not once per name")
}

func TestCompletionNames_LeavesOutCurrentFolderPresets(t *testing.T) {
	userDir, _ := withPresetDir(t)
	cwd := t.TempDir()
	writePreset(t, cwd, "claude.yaml", "claude")
	writePreset(t, userDir, "mine.yaml", "mine")
	names := CompletionNames(cwd)
	require.NotContains(t, names, "claude", "a cloned repo's preset is never offered by Tab")
	require.Contains(t, names, "mine")
	require.Contains(t, names, "claude-code")
	require.Equal(t, StatusUsed, rowsFor(List(cwd), "claude")[0].Status, "it is still listed")
}

func TestList_ReadsEachFolderOnce(t *testing.T) {
	userDir, _ := withPresetDir(t)
	cwd := t.TempDir()
	for i := 0; i < 50; i++ {
		writePreset(t, userDir, "u"+strconv.Itoa(i)+".yaml", "u"+strconv.Itoa(i))
	}
	orig := readDir
	t.Cleanup(func() { readDir = orig })
	reads := map[string]int{}
	readDir = func(dir string) ([]os.DirEntry, error) {
		reads[dir]++
		return orig(dir)
	}
	List(cwd)
	for dir, n := range reads {
		require.LessOrEqual(t, n, 1, "%s was read %d times", dir, n)
	}
}

func TestList_LeavesOutAProjectFileOverTheSizeCap(t *testing.T) {
	_, _ = withPresetDir(t)
	cwd := t.TempDir()
	body := append([]byte("name: big\ninstall: echo hi\n#"), bytes.Repeat([]byte("x"), MaxPresetSize)...)
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "big.yaml"), body, 0o600))
	require.Empty(t, rowsFor(List(cwd), "big"), "a file --preset would refuse as too large is not offered as a preset")
}
