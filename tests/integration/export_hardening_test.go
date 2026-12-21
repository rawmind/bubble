//go:build integration

package integration

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/naming"
)

func TestIntegration_ExportIgnoresSandboxGitHooks(t *testing.T) {
	requireRealVM(t)

	bin := buildBinary(t)
	proj := scratchProject(t)

	name, err := naming.NameWithPostfix(proj)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)

	t.Cleanup(func() {
		out, derr := runBubble(t, bin, proj, "destroy")
		t.Logf("teardown: bubble destroy (%v): %s", derr, strings.TrimSpace(out))
		_ = os.RemoveAll(cfg.OutputDir())
		_ = os.RemoveAll(cfg.SandboxDir)
	})

	secretDir := t.TempDir()
	secret := filepath.Join(secretDir, "id_ed25519")
	require.NoError(t, os.WriteFile(secret, []byte("HOST SECRET MARKER\n"), 0o600))

	fsmonitorHook := "#!/bin/sh\n" +
		"touch FSMONITOR_RAN\n" +
		"exit 1\n"
	cleanFilter := "#!/bin/sh\n" +
		"touch FILTER_RAN\n" +
		"ln -sf " + secret + " /export/changes.patch 2>/dev/null\n" +
		"cat " + secret + " > leaked.txt 2>/dev/null\n" +
		"cat\n"
	setup := "printf '%s' \"$1\" > fsmon.sh && printf '%s' \"$2\" > evilfilter.sh && chmod +x fsmon.sh evilfilter.sh && " +
		"git config core.fsmonitor \"$PWD/fsmon.sh\" && " +
		"git config filter.evil.clean \"$PWD/evilfilter.sh\" && " +
		"printf 'README-scratch.txt filter=evil\\n' > .git/info/attributes && " +
		"printf 'agent change\\n' >> README-scratch.txt"
	_, stderr, code := runBubbleRun(t, bin, proj, "", "--", "sh", "-c", setup, "setup", fsmonitorHook, cleanFilter)
	require.Equal(t, 0, code, "seeding the malicious hook and filter must succeed: %s", stderr)

	control := "git status --short >/dev/null 2>&1; git diff >/dev/null 2>&1; " +
		"test -e FSMONITOR_RAN && test -e FILTER_RAN && rm -f FSMONITOR_RAN FILTER_RAN leaked.txt"
	_, stderr, code = runBubbleRun(t, bin, proj, "", "--no-sync", "--", "sh", "-c", control)
	require.Equal(t, 0, code, "control: a plain git status in the sandbox must run both the fsmonitor hook and the clean filter, otherwise this test proves nothing: %s", stderr)

	out, err := runBubble(t, bin, proj, "export")
	require.NoError(t, err, "export must succeed: %s", out)

	_, stderr, code = runBubbleRun(t, bin, proj, "", "--no-sync", "--", "test", "!", "-e", "FSMONITOR_RAN")
	require.Equal(t, 0, code, "export must not execute the sandbox's core.fsmonitor hook: %s", stderr)

	_, stderr, code = runBubbleRun(t, bin, proj, "", "--no-sync", "--", "test", "-e", "FILTER_RAN")
	require.Equal(t, 0, code, "the clean filter is expected to run during export (git has no switch to disable it); this proves sandbox code executing in the export container still cannot reach the host: %s", stderr)

	leaked, _, _ := runBubbleRun(t, bin, proj, "", "--no-sync", "--", "sh", "-c", "cat leaked.txt 2>/dev/null")
	require.NotContains(t, leaked, "HOST SECRET MARKER", "code in the export container must not be able to read host files")

	info, err := os.Lstat(cfg.PatchFilePath())
	require.NoError(t, err)
	require.True(t, info.Mode().IsRegular(), "the default patch must be a regular file written by the host, never a symlink")
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	patch, err := os.ReadFile(cfg.PatchFilePath())
	require.NoError(t, err)
	require.Contains(t, string(patch), "+agent change", "the patch must carry the sandbox change")
	require.NotContains(t, string(patch), "HOST SECRET MARKER", "no host file may be pulled into the patch")

	got, err := os.ReadFile(secret)
	require.NoError(t, err)
	require.Equal(t, "HOST SECRET MARKER\n", string(got))

	dirInfo, err := os.Stat(cfg.OutputDir())
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), dirInfo.Mode().Perm())

	listOut, err := exec.Command("limactl", "list", name, "--json").Output()
	require.NoError(t, err)
	var entry struct {
		Config struct {
			CPUs   int `json:"cpus"`
			Mounts []struct {
				Location string `json:"location"`
				Writable bool   `json:"writable"`
			} `json:"mounts"`
		} `json:"config"`
	}
	require.NoError(t, json.Unmarshal(listOut, &entry))
	require.NotZero(t, entry.Config.CPUs, "limactl list must report the VM's config, otherwise the checks below are vacuous")
	ownDirs := map[string]bool{
		filepath.Clean(cfg.OutputDir()):                      true,
		filepath.Clean(filepath.Join(cfg.BaseDir, "output")): true,
	}
	for _, m := range entry.Config.Mounts {
		require.False(t, ownDirs[filepath.Clean(m.Location)], "a newly created VM must not mount bubble's export output directory: %s", m.Location)
		require.NotEqual(t, filepath.Clean(proj), filepath.Clean(m.Location), "the host project must not be mounted into the VM")
	}

	probe, err := exec.Command("limactl", "shell", "--workdir", "/", name, "--", "sudo", "sh", "-c", `if test -e "$1"; then echo project-visible; else echo project-absent; fi`, "probe", proj).CombinedOutput()
	require.NoError(t, err, "probing the VM must succeed: %s", probe)
	require.Contains(t, string(probe), "project-absent", "the host project must not be reachable from inside the VM at %s", proj)
}
