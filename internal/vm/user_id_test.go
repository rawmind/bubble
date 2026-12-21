package vm

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

var realRunInImage = runInImage

func init() {
	runInImage = func(vmName, tag string, args ...string) ([]byte, []byte, error) {
		out, err := runShellExec(vmName, append([]string{"sudo", "nerdctl", "run", "--rm", tag}, args...)...)
		return out, nil, err
	}
}

func useRealRunInImage(t *testing.T) {
	t.Helper()
	stubbed := runInImage
	t.Cleanup(func() { runInImage = stubbed })
	runInImage = realRunInImage
}

const strayLogLine = `echo 'level=error msg="forward signal child exited" error="ttrpc: closed"' >&2`

func TestSandboxUserID_IgnoresLogLines(t *testing.T) {
	useRealRunInImage(t)
	stageFakeLimactl(t, strayLogLine+"\necho 1001\n"+strayLogLine)
	id, err := sandboxUserID("vm0", "tag", "-u", "UID", "agent")
	require.NoError(t, err)
	require.Equal(t, "1001", id)
}

func TestSandboxUserID_RefusesAnythingButANumber(t *testing.T) {
	useRealRunInImage(t)
	for name, script := range map[string]string{
		"nothing":      strayLogLine,
		"a log line":   "echo 1001\necho level=error",
		"a word":       "echo agent",
		"failed probe": strayLogLine + "\nexit 1",
	} {
		t.Run(name, func(t *testing.T) {
			stageFakeLimactl(t, script)
			id, err := sandboxUserID("vm0", "tag", "-u", "UID", "agent")
			require.ErrorContains(t, err, "sandbox user UID")
			require.Empty(t, id)
		})
	}
}

func TestBuildImage_SavesNothingWhenTheUserIDIsUnreadable(t *testing.T) {
	useRealRunInImage(t)
	cfg := testConfig(t)
	stageFakeLimactl(t, `case "$*" in *" id -"*) echo garbage ;; esac`)
	require.ErrorContains(t, buildImage(testVMName, cfg), "could not read the sandbox user UID")
	for _, path := range []string{cfg.RunUserIDsCachePath(), cfg.ImageBuiltMarkerPath()} {
		_, err := os.Stat(path)
		require.ErrorIs(t, err, os.ErrNotExist)
	}
}

func TestImageMarker_ADamagedUserIDForcesARebuild(t *testing.T) {
	cfg := testConfig(t)
	src, err := imageSourceFor(testVMName, cfg)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(cfg.ImageBuiltMarkerPath()), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Dir(cfg.RunUserIDsCachePath()), 0o755))
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(renderMarker(src, cfg)), 0o644))
	for content, want := range map[string]bool{
		"1001:1001\n": true,
		"1001:1001\ntime=\"x\" level=error msg=\"forward signal child exited\"\n": false,
	} {
		require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte(content), 0o644))
		current, err := imageMarkerIsCurrent(testVMName, cfg)
		require.NoError(t, err)
		require.Equal(t, want, current, content)
	}
}
