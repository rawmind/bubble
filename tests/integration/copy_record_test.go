//go:build integration

package integration

import (
	"bytes"
	"compress/zlib"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/text/unicode/norm"

	"bubble/internal/config"
	"bubble/internal/naming"
)

type recordMeta struct {
	Generation   int      `json:"generation"`
	Tree         string   `json:"tree"`
	ObjectFormat string   `json:"objectFormat"`
	Git          bool     `json:"git"`
	HostCommit   string   `json:"hostCommit"`
	BubbleIgnore []string `json:"bubbleignore"`
}

func readRecordMeta(t *testing.T, dir string) recordMeta {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "record.json"))
	require.NoError(t, err)
	var m recordMeta
	require.NoError(t, json.Unmarshal(data, &m))
	return m
}

func recordTree(t *testing.T, dir, tree string) map[string]string {
	t.Helper()
	cmd := exec.Command("git", "ls-tree", "-r", "-z", tree)
	cmd.Env = append(os.Environ(), "GIT_DIR="+filepath.Join(dir, "git"))
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	got := map[string]string{}
	for _, rec := range strings.Split(string(out), "\x00") {
		if rec == "" {
			continue
		}
		meta, name, _ := strings.Cut(rec, "\t")
		got[name] = strings.Fields(meta)[0]
	}
	return got
}

func readRecordList(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	require.NoError(t, err)
	defer f.Close()
	zr, err := zlib.NewReader(f)
	require.NoError(t, err)
	data, err := io.ReadAll(zr)
	require.NoError(t, err)
	var out []string
	for _, rec := range bytes.Split(data, []byte{0}) {
		if len(rec) > 0 {
			out = append(out, string(rec))
		}
	}
	return out
}

func TestIntegration_CopyRecord(t *testing.T) {
	requireRealVM(t)

	bin := buildBinary(t)
	proj := scratchProject(t)
	lib := scratchProject(t)

	require.NoError(t, os.WriteFile(filepath.Join(proj, ".gitignore"), []byte("node_modules/\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(proj, "node_modules", "pkg"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(proj, "node_modules", "pkg", "index.js"), []byte("x\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(proj, "run.sh"), []byte("#!/bin/sh\n"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(proj, norm.NFD.String("caf\u00e9.txt")), []byte("c\n"), 0o644))
	require.NoError(t, os.Symlink("run.sh", filepath.Join(proj, "link")))
	require.NoError(t, os.WriteFile(filepath.Join(proj, ".bubbleignore"), []byte("secret/\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(proj, "secret"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(proj, "secret", "key"), []byte("k\n"), 0o644))
	inner := filepath.Join(proj, "inner")
	require.NoError(t, os.MkdirAll(inner, 0o755))
	out, err := hostGit(t, inner, "init", "-q")
	require.NoError(t, err, out)
	require.NoError(t, os.WriteFile(filepath.Join(inner, "in.txt"), []byte("i\n"), 0o644))
	out, err = hostGit(t, proj, "add", ".gitignore", "run.sh", "link", ".bubbleignore")
	require.NoError(t, err, out)
	out, err = hostGit(t, proj, "commit", "-q", "-m", "base")
	require.NoError(t, err, out)
	require.NoError(t, os.WriteFile(filepath.Join(lib, "lib.txt"), []byte("L\n"), 0o644))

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

	stdout, stderr, code := runBubbleRun(t, bin, proj, "", "--with", lib+"=lib", "--", "true")
	require.Equal(t, 0, code, "stdout: %s\nstderr: %s", stdout, stderr)
	require.NotContains(t, stderr, "could not read the change times", "the jail reads the copy right after the push")

	mainDir := filepath.Join(cfg.SandboxDir, "base", "main")
	m := readRecordMeta(t, mainDir)
	require.Equal(t, 1, m.Generation)
	require.True(t, m.Git)
	require.Equal(t, []string{"secret/"}, m.BubbleIgnore)
	head, err := hostGit(t, proj, "rev-parse", "HEAD")
	require.NoError(t, err)
	require.Equal(t, strings.TrimSpace(head), m.HostCommit)

	tree := recordTree(t, mainDir, m.Tree)
	require.Equal(t, "100755", tree["run.sh"])
	require.Equal(t, "120000", tree["link"])
	require.Equal(t, "100644", tree[norm.NFD.String("caf\u00e9.txt")])
	require.NotContains(t, tree, "node_modules/pkg/index.js")
	require.NotContains(t, tree, "secret/key")
	require.NotContains(t, tree, "inner/in.txt")

	visible := strings.Join(readRecordList(t, filepath.Join(mainDir, "visible.1.z")), "\n")
	require.Contains(t, visible, " node_modules/pkg/index.js")
	require.NotContains(t, visible, "secret")
	require.Equal(t, []string{"inner"}, readRecordList(t, filepath.Join(mainDir, "nested.1.z")))
	hints := readRecordList(t, filepath.Join(mainDir, "ctime.1.z"))
	require.NotEmpty(t, hints, "the copy's change times are stored as hints")
	require.Contains(t, strings.Join(hints, "\n"), " run.sh")

	libDir := filepath.Join(cfg.SandboxDir, "base", "repo-lib")
	lm := readRecordMeta(t, libDir)
	require.Equal(t, "100644", recordTree(t, libDir, lm.Tree)["lib.txt"])
	require.NotEmpty(t, readRecordList(t, filepath.Join(libDir, "ctime.1.z")), "an added repo gets hints too")

	require.NoError(t, os.WriteFile(filepath.Join(proj, "run.sh"), []byte("#!/bin/sh\necho 2\n"), 0o755))
	stdout, stderr, code = runBubbleRun(t, bin, proj, "", "--sync", "--with", lib+"=lib", "--", "true")
	require.Equal(t, 0, code, "stdout: %s\nstderr: %s", stdout, stderr)
	m2 := readRecordMeta(t, mainDir)
	require.Equal(t, 2, m2.Generation)
	require.NotEqual(t, m.Tree, m2.Tree)
	require.NoFileExists(t, filepath.Join(mainDir, "visible.1.z"))
}
