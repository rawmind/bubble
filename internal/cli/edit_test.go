package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWorkspacesEdit(t *testing.T) {
	home, _ := workspacesFixture(t)
	dir := filepath.Join(home, ".config", "bubble", "workspaces")
	file := filepath.Join(dir, "acme.yaml")
	bin := filepath.Join(home, "my editors")
	require.NoError(t, os.Mkdir(bin, 0o755))
	script := filepath.Join(bin, "ed.sh")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\necho \"$#:$1:$2\"\ncat >\"$2\"\n"), 0o755))
	require.NoError(t, os.WriteFile(file, []byte("main: [broken\n"), 0o600))
	t.Setenv("VISUAL", "false")
	t.Setenv("EDITOR", "'"+script+"' --wait")

	edit := func(typed string, args ...string) (string, string, error) {
		var stdout, stderr bytes.Buffer
		cmd := newWorkspacesCmd()
		cmd.SilenceErrors, cmd.SilenceUsage = true, true
		cmd.SetIn(strings.NewReader(typed))
		cmd.SetOut(&stdout)
		cmd.SetErr(&stderr)
		cmd.SetArgs(append([]string{"edit"}, args...))
		err := cmd.Execute()
		return stdout.String(), stderr.String(), err
	}

	out, notes, err := edit("main: ~/app\n", "acme")
	require.NoError(t, err)
	require.Equal(t, "2:--wait:"+file+"\n", out)
	require.Contains(t, notes, "workspace acme is valid")

	_, _, err = edit("main: ~/app\nprests: [x]\n", "acme")
	require.ErrorContains(t, err, "prests")
	require.ErrorContains(t, err, "Your changes are saved")
	kept, readErr := os.ReadFile(file)
	require.NoError(t, readErr)
	require.Equal(t, "main: ~/app\nprests: [x]\n", string(kept))

	interrupted := filepath.Join(bin, "interrupted.sh")
	require.NoError(t, os.WriteFile(interrupted, []byte("#!/bin/sh\ntrap : INT\nkill -INT $$ $PPID\necho 'main: ~/app' >\"$1\"\n"), 0o755))
	t.Setenv("EDITOR", "'"+interrupted+"'")
	_, _, err = edit("", "acme")
	require.NoError(t, err, "Ctrl-C in the editor must not end bubble or lose the check")

	_, _, err = edit("", "other")
	require.ErrorContains(t, err, "there is no workspace other")
	require.NoFileExists(t, filepath.Join(dir, "other.yaml"))
	_, _, err = edit("", "../acme")
	require.ErrorContains(t, err, "is not allowed")

	t.Setenv("EDITOR", "")
	_, _, err = edit("", "acme")
	require.ErrorContains(t, err, `the editor "false" failed: exit status 1`)
	t.Setenv("VISUAL", " ")
	require.Equal(t, "vi", editorCommand())
}
