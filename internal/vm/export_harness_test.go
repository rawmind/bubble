package vm

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/copyrecord"
	"bubble/internal/export/exporttest"
	"bubble/internal/hostexport"
)

type exportHarness struct {
	t          *testing.T
	cfg        config.Config
	host       string
	sandbox    string
	sources    map[string]string
	scripts    []string
	beforeRead func(script string, call int)
	tarExit    int
	applyCalls [][]string
	pulled     [][]string
	failApply  bool
	tarStream  func(names []string) []byte
	gnuPath    string
}

func newExportHarness(t *testing.T) *exportHarness {
	t.Helper()
	host := hostRepoForRecordTest(t)
	runGit(t, host, "config", "user.email", "bubble-test@example.com")
	runGit(t, host, "config", "user.name", "bubble-test")
	cfg := config.Config{
		MainRepo:       "proj",
		Name:           "bubble-exporttest-0000000000000000",
		SandboxDir:     realTestDir(t),
		BaseDir:        realTestDir(t),
		ContainerdUser: "wanderer",
	}
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))
	h := &exportHarness{t: t, cfg: cfg, host: host, sandbox: realTestDir(t), sources: map[string]string{}}
	h.sources[""] = h.sandbox

	origLookup, origApply := lookupHostGit, runHostGitApply
	t.Cleanup(func() { lookupHostGit, runHostGitApply = origLookup, origApply })
	lookupHostGit = func(string) (string, error) { return "/usr/bin/git", nil }
	runHostGitApply = func(projectDir string, patch []byte, args ...string) ([]byte, error) {
		h.applyCalls = append(h.applyCalls, append([]string{projectDir}, args...))
		if h.failApply && !slices.Contains(args, "--check") {
			return []byte("error: simulated failure"), fmt.Errorf("exit status 1")
		}
		return origApply(projectDir, patch, args...)
	}
	return h
}

func (h *exportHarness) write(dir, name, content string) {
	h.t.Helper()
	writeRecordTestFile(h.t, dir, name, content)
}

func (h *exportHarness) commitAll() {
	h.t.Helper()
	runGit(h.t, h.host, "add", "-A")
	runGit(h.t, h.host, "commit", "-q", "-m", "c", "--allow-empty")
}

func (h *exportHarness) copyIn() {
	h.t.Helper()
	h.copyInto(h.host, h.sandbox, "")
}

func (h *exportHarness) copyInto(source, dest, repo string) {
	h.t.Helper()
	rules, err := hostexport.ReadRules(source)
	require.NoError(h.t, err)
	filters := rsyncFilters(rules)
	job := copyrecord.Job{
		Source:      source,
		Dir:         copyRecordDir(h.cfg, copyRecordKey(repo)),
		Filters:     filters,
		IgnoreRules: rules,
		Notices:     io.Discard,
	}
	push := func() ([]string, error) {
		args := append([]string{"-a", "--delete", "--delete-excluded"}, filters...)
		args = append(append(args, copyrecord.PushFlags()...), source+"/", dest+"/")
		out, err := exec.Command("rsync", args...).CombinedOutput()
		return copyrecord.PushResult(out, err)
	}
	require.NoError(h.t, copyrecord.Run(job, push))
	require.NoError(h.t, listIntoRecord(job.Dir, h.Reader(repo)))
}

func (h *exportHarness) export(opts ExportOptions) (string, string, error) {
	h.t.Helper()
	var info bytes.Buffer
	if opts.InfoWriter == nil {
		opts.InfoWriter = &info
	}
	var err error
	_, stderr := captureOutput(h.t, func() {
		err = exportChanges(h, h.cfg, h.host, opts)
	})
	return info.String(), stderr, err
}

func (h *exportHarness) patch(opts ExportOptions) string {
	h.t.Helper()
	_, stderr, err := h.export(opts)
	require.NoError(h.t, err, stderr)
	data, err := os.ReadFile(h.cfg.PatchFilePath())
	require.NoError(h.t, err)
	return string(data)
}

func rsyncFilters(rules []string) []string {
	var includes, excludes []string
	for _, r := range rules {
		if rest, ok := strings.CutPrefix(r, "!"); ok {
			includes = append(includes, "--include", rest)
		} else {
			excludes = append(excludes, "--exclude", r)
		}
	}
	return append(includes, excludes...)
}

func (h *exportHarness) Prepare() error { return nil }

func (h *exportHarness) Lock(run func() error) error { return run() }

func (h *exportHarness) CheckCopied([]string) error { return nil }

func (h *exportHarness) Reader(repo string) sandboxReader {
	root := h.sources[repo]
	return func(stdin []byte, script string, consume func(io.Reader) error) error {
		h.scripts = append(h.scripts, script)
		if h.beforeRead != nil {
			h.beforeRead(script, len(h.scripts))
		}
		if root == "" {
			return fmt.Errorf("no sandbox folder for repo %q", repo)
		}
		if h.gnuPath != "" {
			return h.runScript(root, stdin, script, consume)
		}
		if script == pullScript {
			names := strings.Split(strings.TrimSuffix(string(stdin), "\x00"), "\x00")
			h.pulled = append(h.pulled, names)
			if h.tarStream != nil {
				return consume(bytes.NewReader(h.tarStream(names)))
			}
		}
		out, err := exporttest.Answer(root, script, stdin, h.tarExit)
		if err != nil {
			return err
		}
		return consume(bytes.NewReader(out))
	}
}

func (h *exportHarness) runScript(root string, stdin []byte, script string, consume func(io.Reader) error) error {
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Dir = root
	cmd.Env = []string{"PATH=" + h.gnuPath + ":/usr/bin:/bin", "LC_ALL=C", "TZ=UTC"}
	cmd.Stdin = bytes.NewReader(stdin)
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	err := cmd.Run()
	if cerr := consume(&out); cerr != nil {
		return cerr
	}
	if err != nil {
		return fmt.Errorf("%w: %s", err, stderr.String())
	}
	return nil
}

func (h *exportHarness) count(script string) int {
	n := 0
	for _, s := range h.scripts {
		if s == script {
			n++
		}
	}
	return n
}

func recordTree(t *testing.T, h *exportHarness, key string) string {
	t.Helper()
	rec, err := copyrecord.Open(copyRecordDir(h.cfg, key))
	require.NoError(t, err)
	return rec.Tree
}
