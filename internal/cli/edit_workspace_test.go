package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/vm"
)

func editWith(typed string, name string) (string, string, error) {
	var stdout, stderr bytes.Buffer
	cmd := newWorkspacesCmd()
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	cmd.SetIn(strings.NewReader(typed))
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"edit", name})
	err := cmd.Execute()
	return stdout.String(), stderr.String(), err
}

func editFixture(t *testing.T) (home, file string) {
	t.Helper()
	home, _ = workspacesFixture(t)
	file = filepath.Join(home, ".config", "bubble", "workspaces", "acme.yaml")
	require.NoError(t, os.WriteFile(file, []byte("main: [broken\n"), 0o600))
	t.Setenv("VISUAL", "false")
	t.Setenv("EDITOR", editorScript(t, home, `cat >"$1"`))
	return home, file
}

func editorScript(t *testing.T, home, body string) string {
	t.Helper()
	dir := filepath.Join(home, "my editors")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	script := filepath.Join(dir, "ed.sh")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\n"+body+"\n"), 0o755))
	return "'" + script + "'"
}

func TestWorkspacesEditStartsTheEditor(t *testing.T) {
	home, file := editFixture(t)
	require.NoError(t, os.WriteFile(file, []byte("main: ~/app\n"), 0o600))
	script := editorScript(t, home, `echo "$MODE:$#:$1:$2"`)
	t.Setenv("EDITOR", "MODE=x "+script+" --wait")
	out, notes, err := editWith("", "acme")
	require.NoError(t, err)
	require.Equal(t, "x:2:--wait:"+file+"\n", out)
	require.Contains(t, notes, "workspace acme is valid")

	t.Setenv("EDITOR", "")
	_, _, err = editWith("", "acme")
	require.ErrorContains(t, err, `the editor "false" ended with an error: exit status 1; the workspace file is valid`)
	t.Setenv("VISUAL", " ")
	require.Equal(t, "vi", editorCommand())
	t.Setenv("EDITOR", "no-such-editor")
	_, _, err = editWith("", "acme")
	require.ErrorContains(t, err, "set EDITOR to the one you want")
}

func TestWorkspacesEditChecksWhatAStartChecks(t *testing.T) {
	home, file := editFixture(t)
	for body, want := range map[string]string{
		"main: ~/app\nprests: [x]\n":                           "prests",
		"main: ~/app\npresets: [no-such]\n":                    "no-such",
		"main: ~/app\ndockerfile: ~/nope\n":                    "cannot read Dockerfile",
		"main: ~/app\nrepos: [{path: ~/nope}]\n":               "does not exist",
		"main: ~/app\nrepos: [{path: ~/app}]\n":                "is this project",
		"main: ~/app\nrepos: [{path: ~/lib}, {path: ~/lib}]\n": "more than once",
	} {
		t.Run(want, func(t *testing.T) {
			_, notes, err := editWith(body, "acme")
			require.ErrorContains(t, err, want)
			require.ErrorContains(t, err, "The file is kept; run `bubble workspaces edit acme`")
			require.NotContains(t, notes, "is valid")
			kept, readErr := os.ReadFile(file)
			require.NoError(t, readErr)
			require.Equal(t, body, string(kept))
			out, _, err := runWorkspaces(t, "ls")
			require.NoError(t, err)
			require.Regexp(t, `(?m)^acme +\S+ +invalid$`, out)
			require.Contains(t, out, want)
		})
	}

	cfg := sandboxConfig(t, filepath.Join(home, "app"))
	require.NoError(t, config.WriteBinding(cfg, config.Binding{VM: vm.SharedVMName, Mode: config.BindingModeShared}))
	_, notes, err := editWith("main: ~/app\npresets: [claude-code]\nrepos: [{path: ~/lib}]\n", "acme")
	require.NoError(t, err)
	require.Contains(t, notes, "add shared: true to the file")
	out, _, err := runWorkspaces(t, "ls")
	require.NoError(t, err)
	require.Regexp(t, `acme .*needs --shared\n`, out)
	require.NotContains(t, out, "Problems")

	_, notes, err = editWith("main: ~/app\nshared: true\npresets: [claude-code]\nrepos: [{path: ~/lib}]\n", "acme")
	require.NoError(t, err)
	require.NotContains(t, notes, "add shared: true")
	out, _, err = runWorkspaces(t, "ls")
	require.NoError(t, err)
	require.Regexp(t, `acme .*ok\n`, out)

	require.NoError(t, config.WriteRepos(cfg, config.Repos{Main: "app", Added: []config.Repo{{Name: "gone", Path: filepath.Join(home, "gone")}}}))
	_, _, err = editWith("main: ~/app\n", "acme")
	require.ErrorContains(t, err, "bubble repo rm gone")
	require.ErrorContains(t, err, "add --ws acme to the bubble commands above")
}

func TestWorkspacesLsDoesNotWaitForAPipe(t *testing.T) {
	home, file := editFixture(t)
	require.NoError(t, syscall.Mkfifo(filepath.Join(home, "pipe"), 0o600))
	require.NoError(t, os.WriteFile(file, []byte("main: ~/app\ndockerfile: ~/pipe\n"), 0o600))
	out, _, err := runWorkspaces(t, "ls")
	require.NoError(t, err)
	require.Contains(t, out, "is not a regular file")
}

func TestWorkspacesEditAfterTheEditorFailed(t *testing.T) {
	home, _ := editFixture(t)
	t.Setenv("EDITOR", editorScript(t, home, `cat >"$1"; exit 3`))
	_, notes, err := editWith("main: ~/nope\n", "acme")
	require.ErrorContains(t, err, "does not exist")
	require.Contains(t, notes, "ended with an error: exit status 3")

	t.Setenv("EDITOR", editorScript(t, home, `rm "$1"`))
	_, _, err = editWith("", "acme")
	require.ErrorContains(t, err, "there is no workspace acme")
	require.NotContains(t, err.Error(), "The file is kept")
}

func TestWorkspacesEditRefusesWhatIsNotAFile(t *testing.T) {
	home, file := editFixture(t)
	dir := filepath.Dir(file)
	t.Setenv("EDITOR", editorScript(t, home, `echo started`))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "folder.yaml"), 0o755))
	require.NoError(t, os.Symlink("/nowhere", filepath.Join(dir, "link.yaml")))
	for name, want := range map[string]string{
		"other": "there is no workspace other", "../acme": "is not allowed",
		"folder": "is not a regular file", "link": "is a link to a file that does not exist",
	} {
		out, _, err := editWith("", name)
		require.ErrorContains(t, err, want)
		require.Empty(t, out)
	}
	require.NoFileExists(t, filepath.Join(dir, "other.yaml"))
	_, _, err := runWorkspaces(t, "create", "acme")
	require.ErrorContains(t, err, "bubble workspaces edit acme")
}

func TestWorkspacesEditSurvivesCtrlC(t *testing.T) {
	const helper = "BUBBLE_TEST_EDIT_PID"
	if os.Getenv(helper) != "" {
		require.NoError(t, os.Setenv(helper, strconv.Itoa(os.Getpid())))
		_, notes, err := editWith("", "acme")
		require.NoError(t, err)
		require.Contains(t, notes, "is valid")
		return
	}
	home, _ := editFixture(t)
	editor := editorScript(t, home, `trap : INT; kill -INT $$ $PPID $`+helper+`; echo 'main: ~/app' >"$1"`)
	cmd := exec.Command(os.Args[0], "-test.run=^TestWorkspacesEditSurvivesCtrlC$")
	cmd.Env = append(os.Environ(), helper+"=start", "EDITOR="+editor)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "Ctrl-C in the editor must not end bubble or lose the check: %s", out)
}

func TestWorkspacesEditCompletesNames(t *testing.T) {
	editFixture(t)
	out, err := execRoot(t, []string{"__complete", "workspaces", "edit", "ac"})
	require.NoError(t, err)
	require.Contains(t, out, "acme\n")
	out, err = execRoot(t, []string{"__complete", "workspaces", "edit", "acme", ""})
	require.NoError(t, err)
	require.NotContains(t, out, "acme\n")
}
