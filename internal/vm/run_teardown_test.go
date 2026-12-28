package vm

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const scriptRunName = "bubble-x-run-abc"

func runTeardownScript(t *testing.T, script string, tools map[string]string, args ...string) (string, string, int) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	require.NoError(t, os.Mkdir(bin, 0o755))
	for name, body := range tools {
		require.NoError(t, os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755))
	}
	stopped := filepath.Join(dir, "stopped")
	cmd := exec.Command("/bin/sh", append([]string{"-c", strings.ReplaceAll(script, stoppedRunsDir, stopped), "bubble-test"}, args...)...)
	cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "STATE=" + dir}
	out, err := cmd.CombinedOutput()
	if err != nil {
		var exitErr *exec.ExitError
		require.ErrorAs(t, err, &exitErr)
	}
	return string(out), dir, cmd.ProcessState.ExitCode()
}

func TestStartRunScript_PassesArgumentsAndExitCode(t *testing.T) {
	out, _, code := runTeardownScript(t, startRunScript, map[string]string{
		"awk":       "echo 11000000",
		"systemctl": "exit 0",
		"nerdctl":   `printf '<%s>' "$@"; exit 7`,
	}, scriptRunName, "nerdctl", "run", "", "a b", "$(id)")
	require.Equal(t, "<run><--cgroup-parent><bubble.slice><--memory><9951424k><><a b><$(id)>", out)
	require.Equal(t, 7, code)
}

func TestStartRunScript_LimitsMemory(t *testing.T) {
	cases := map[string]struct {
		awk, systemctl, want string
	}{
		"leaves 1 GiB to the VM":     {awk: "echo 11000000", systemctl: `echo "$@"`, want: "set-property --runtime bubble.slice MemoryMax=9951424K\nstarted\n"},
		"a small VM keeps half":      {awk: "echo 1500000", systemctl: `echo "$@"`, want: "set-property --runtime bubble.slice MemoryMax=750000K\nstarted\n"},
		"unknown memory":             {awk: "exit 0", systemctl: "exit 0"},
		"the limit could not be set": {awk: "echo 11000000", systemctl: "exit 1"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			out, _, code := runTeardownScript(t, startRunScript, map[string]string{
				"awk": tc.awk, "systemctl": tc.systemctl, "nerdctl": "echo started",
			}, scriptRunName, "nerdctl", "run")
			require.Equal(t, tc.want, out)
			require.Equal(t, tc.want == "", code != 0, "without a limit the sandbox must not start")
		})
	}
}

func TestStartRunScript_DoesNotStartAfterTheRunWasStopped(t *testing.T) {
	script := `mkdir -p ` + stoppedRunsDir + `; : > ` + stoppedRunsDir + `/"$1"` + "\n" + startRunScript
	out, _, code := runTeardownScript(t, script, map[string]string{"nerdctl": "echo started"}, scriptRunName, "nerdctl", "run")
	require.Empty(t, out)
	require.Equal(t, 130, code)
}

func TestRemoveRunScript(t *testing.T) {
	const listOnce = `[ "$1" = ps ] || exit 0
n=$(cat "$STATE/n" 2>/dev/null || echo 0); echo $((n + 1)) > "$STATE/n"
[ "$n" -ne 1 ] || echo ` + scriptRunName
	cases := map[string]struct {
		pkill, nerdctl string
		code           int
		checks         string
	}{
		"gone":                            {pkill: "exit 1", nerdctl: `[ "$1" != ps ] || echo x >> "$STATE/n"`, code: 0, checks: "x\nx"},
		"appears between two checks":      {pkill: "exit 0", nerdctl: listOnce, code: 0, checks: "4"},
		"never goes away":                 {pkill: "exit 1", nerdctl: `[ "$1" != ps ] || echo ` + scriptRunName, code: 1},
		"containers cannot be listed":     {pkill: "exit 1", nerdctl: "exit 1", code: 1},
		"starting command not searchable": {pkill: "exit 127", nerdctl: "exit 0", code: 1},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			out, dir, code := runTeardownScript(t, removeRunScript, map[string]string{
				"pkill": tc.pkill, "nerdctl": tc.nerdctl, "sleep": "exit 0",
			}, scriptRunName[:1], scriptRunName[1:])
			require.Equal(t, tc.code, code, out)
			require.FileExists(t, filepath.Join(dir, "stopped", scriptRunName))
			if tc.checks != "" {
				got, err := os.ReadFile(filepath.Join(dir, "n"))
				require.NoError(t, err)
				require.Equal(t, tc.checks, strings.TrimSpace(string(got)))
			}
		})
	}
}
