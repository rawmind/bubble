package vm

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/preset"
)

func keysPreset(t *testing.T) preset.Preset {
	t.Helper()
	dir := realTestDir(t)
	orig := preset.UserPresetDir
	t.Cleanup(func() { preset.UserPresetDir = orig })
	preset.UserPresetDir = func() string { return dir }
	file := filepath.Join(dir, "keys.yaml")
	doc := "name: keys\nmounts:\n  - {path: .ssh, kind: dir, mode: \"0700\"}\ncopy:\n  - {from: " + filepath.Join(dir, "key") + ", to: .ssh/key}\n"
	require.NoError(t, os.WriteFile(file, []byte(doc), 0o600))
	p, err := preset.LoadFile(file)
	require.NoError(t, err)
	return p
}

func TestAMissingPresetFileStopsTheStartBeforeTheVM(t *testing.T) {
	routeShellOutputToShellExec(t)
	origList := runList
	t.Cleanup(func() { runList = origList })
	calls := 0
	runList = func(string) ([]byte, error) { calls++; return nil, nil }
	cfg := mountSetTestConfig(t, keysPreset(t))
	err := Ensure(cfg.Name, cfg)
	require.ErrorContains(t, err, "the file does not exist")
	require.Zero(t, calls)
	require.NoError(t, copyPresetFiles(cfg.Name, cfg, nil))
}

func TestOnlyASessionStartCopiesPresetFiles(t *testing.T) {
	restoreEnsureVars(t)
	origInput := runShellInput
	t.Cleanup(func() { runShellInput = origInput })
	runList = func(string) ([]byte, error) { return []byte(`{"name":"x","status":"Running"}`), nil }
	runShellExec = func(string, ...string) ([]byte, error) { return []byte("present\n"), nil }
	var sent [][]byte
	runShellInput = func(_ string, in []byte, _ ...string) ([]byte, error) { sent = append(sent, in); return nil, nil }

	p := keysPreset(t)
	cfg := ensureTestConfig(t)
	cfg.Presets = []preset.Preset{p}
	require.NoError(t, os.MkdirAll(cfg.SandboxDir, 0o755))
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(markerHashFor(t, cfg)+"\n2026-01-01T00:00:00Z\n"), 0o644))
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))
	name := "bubble-ensuretest-0000000000000000"

	require.NoError(t, ensure(name, cfg, false), "an observer does not need the file")
	require.NoError(t, EnsureExisting(name, cfg))
	require.Empty(t, sent)

	require.NoError(t, os.WriteFile(p.Copy[0].From, []byte("TOPSECRET"), 0o600))
	require.NoError(t, Ensure(name, cfg))
	require.Len(t, sent, 1)
	require.Contains(t, string(sent[0]), "TOPSECRET")
}

func TestPresetFilesNeverShowUpInTheCommand(t *testing.T) {
	origInput := runShellInput
	t.Cleanup(func() { runShellInput = origInput })
	var stdin []byte
	var argv []string
	runShellInput = func(_ string, in []byte, args ...string) ([]byte, error) {
		stdin, argv = in, args
		return nil, nil
	}
	files := []preset.HostFile{{Preset: "keys", From: "~/.ssh/key", To: ".ssh/key", Data: []byte("TOPSECRET")}}
	for _, name := range []string{"bubble-x", SharedVMName} {
		cfg := mountSetTestConfig(t, keysPreset(t))
		var err error
		_, stderr := captureOutput(t, func() { err = copyPresetFiles(name, cfg, files) })
		require.NoError(t, err)
		require.Contains(t, string(stdin), "TOPSECRET")
		require.NotContains(t, strings.Join(argv, " "), "TOPSECRET")
		require.NotContains(t, stderr, "TOPSECRET")
		require.Contains(t, stderr, `copying "~/.ssh/key" from your Mac`)
		require.Contains(t, argv[len(argv)-1], "cd '"+cfg.PresetPath(name, ".ssh")+"'")
	}
}

func runCopyScript(t *testing.T, home string, files []preset.HostFile) (string, error) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("needs GNU mv, as in the VM")
	}
	cfg := config.Config{MainRepo: "proj", Name: "bubble-x", ContainerdUser: "wanderer"}
	archive, err := presetFilesArchive(files, strconv.Itoa(os.Getuid()), strconv.Itoa(os.Getgid()))
	require.NoError(t, err)
	cmd := exec.Command("sh", "-c", strings.ReplaceAll(presetCopyScript("bubble-x", cfg, files), "/home/wanderer", home))
	cmd.Stdin = bytes.NewReader(archive)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestTheCopyScriptReplacesFilesAndNeverFollowsLinks(t *testing.T) {
	home := realTestDir(t)
	ssh := filepath.Join(home, ".ssh")
	require.NoError(t, os.Mkdir(ssh, 0o700))
	files := []preset.HostFile{{To: ".ssh/a", Data: []byte("one")}, {To: ".ssh/-b", Data: []byte("two\x00")}}
	out, err := runCopyScript(t, home, files)
	require.NoError(t, err, out)
	require.Equal(t, "one", readFile(t, filepath.Join(ssh, "a")))
	require.Equal(t, "two\x00", readFile(t, filepath.Join(ssh, "-b")))
	info, err := os.Stat(filepath.Join(ssh, "a"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode())

	outside := filepath.Join(home, "outside")
	require.NoError(t, os.WriteFile(outside, []byte("safe"), 0o600))
	require.NoError(t, os.Remove(filepath.Join(ssh, "a")))
	require.NoError(t, os.Symlink(outside, filepath.Join(ssh, "a")))
	files[0].Data = []byte("new")
	out, err = runCopyScript(t, home, files)
	require.NoError(t, err, out)
	require.Equal(t, "safe", readFile(t, outside))
	require.Equal(t, "new", readFile(t, filepath.Join(ssh, "a")))

	require.NoError(t, os.Remove(filepath.Join(ssh, "a")))
	require.NoError(t, os.MkdirAll(filepath.Join(ssh, "a", "full"), 0o755))
	out, err = runCopyScript(t, home, files)
	require.NoError(t, err, out)
	require.Equal(t, "new", readFile(t, filepath.Join(ssh, "a")), "a folder in its place does not block the start")

	target := filepath.Join(home, "target")
	require.NoError(t, os.Rename(ssh, target))
	require.NoError(t, os.Symlink(target, ssh))
	files[0].Data = []byte("redirected")
	out, err = runCopyScript(t, home, files)
	require.Error(t, err)
	require.Contains(t, out, "refusing to follow symlink")
	require.Equal(t, "new", readFile(t, filepath.Join(target, "a")))
}
