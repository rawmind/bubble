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
	"time"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/copyrecord"
	"bubble/internal/export/exporttest"
)

type exportHarness struct {
	t            *testing.T
	cfg          config.Config
	host         string
	sandbox      string
	sources      map[string]string
	scripts      []string
	beforeRead   func(script string, call int)
	tarExit      int
	applyCalls   [][]string
	pulled       [][]string
	failApply    bool
	failList     bool
	tarStream    func(names []string) []byte
	probeStubbed bool
	gnuPath      string
}

const harnessGuestHome = "/home/lima"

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
	h.sources[h.vmPath("")] = h.sandbox

	origLookup, origEnsure, origShell, origOut, origJail, origApply := lookupHostGit, ensureExistingVM, runShellExec, runShellOutput, runJailCommand, runHostGitApply
	t.Cleanup(func() {
		lookupHostGit, ensureExistingVM, runShellExec, runShellOutput, runJailCommand, runHostGitApply = origLookup, origEnsure, origShell, origOut, origJail, origApply
	})
	stubUnfinishedCopy(t, false)
	lookupHostGit = func(string) (string, error) { return "/usr/bin/git", nil }
	ensureExistingVM = func(string, config.Config) error { return nil }
	runShellExec = func(_ string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "nerdctl image inspect"):
			return nil, nil
		case joined == "sh -c echo $HOME":
			return []byte(harnessGuestHome + "\n"), nil
		}
		for _, a := range args {
			switch a {
			case "jail-check":
				return []byte("bubble-jail: ok\n"), nil
			case "jail-rm":
				return nil, nil
			}
		}
		return nil, fmt.Errorf("unexpected VM call: %q", args)
	}
	runShellOutput = func(name string, args ...string) ([]byte, []byte, error) {
		out, err := runShellExec(name, args...)
		return out, nil, err
	}
	runJailCommand = h.jail
	runHostGitApply = func(projectDir string, patch []byte, args ...string) ([]byte, error) {
		h.applyCalls = append(h.applyCalls, append([]string{projectDir}, args...))
		if h.failApply && !slices.Contains(args, "--check") {
			return []byte("error: simulated failure"), fmt.Errorf("exit status 1")
		}
		return origApply(projectDir, patch, args...)
	}
	return h
}

func (h *exportHarness) vmPath(added string) string {
	if added == "" {
		return harnessGuestHome + "/" + workspaceRelPathFor(h.cfg.Name, h.cfg)
	}
	dest, _ := addedRepoPaths(harnessGuestHome, h.cfg.Name, h.cfg, added)
	return dest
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
	h.copyInto(h.host, h.sandbox, copyRecordKey(""), h.vmPath(""))
}

func (h *exportHarness) copyInto(source, dest, key, vmPath string) {
	h.t.Helper()
	ignore, err := readBubbleIgnore(source)
	require.NoError(h.t, err)
	job := copyrecord.Job{
		Source:      source,
		Dir:         copyRecordDir(h.cfg, key),
		Filters:     ignore.toRsyncArgs(),
		IgnoreRules: ignore.rulesInOrder(),
		Notices:     io.Discard,
	}
	push := func() ([]string, error) {
		args := append([]string{"-a", "--delete", "--delete-excluded"}, ignore.toRsyncArgs()...)
		args = append(append(args, copyrecord.PushFlags()...), source+"/", dest+"/")
		out, err := exec.Command("rsync", args...).CombinedOutput()
		return copyrecord.PushResult(out, err)
	}
	require.NoError(h.t, copyrecord.Run(job, push))
	defaultSaveCopyListing(lockFor(h.cfg), h.cfg.Name, h.cfg, vmPath, job.Dir)
}

func (h *exportHarness) export(opts ExportOptions) (string, string, error) {
	h.t.Helper()
	var info bytes.Buffer
	if opts.InfoWriter == nil {
		opts.InfoWriter = &info
	}
	var err error
	_, stderr := captureOutput(h.t, func() {
		err = ExportChanges(h.cfg.Name, h.cfg, h.host, opts)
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

func (h *exportHarness) sourceOf(args []string) string {
	for _, a := range args {
		if rest, ok := strings.CutPrefix(a, "type=bind,src="); ok {
			src, _, _ := strings.Cut(rest, ",")
			return h.sources[src]
		}
	}
	return ""
}

func (h *exportHarness) jail(_ string, _ time.Duration, stdin []byte, consume func(io.Reader) error, args ...string) ([]byte, error) {
	script := args[len(args)-1]
	h.scripts = append(h.scripts, script)
	if h.beforeRead != nil {
		h.beforeRead(script, len(h.scripts))
	}
	root := h.sourceOf(args)
	if root == "" {
		return nil, fmt.Errorf("no sandbox folder for %q", args)
	}
	if h.gnuPath != "" {
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Dir = root
		cmd.Env = []string{"PATH=" + h.gnuPath + ":/usr/bin:/bin", "LC_ALL=C", "TZ=UTC"}
		cmd.Stdin = bytes.NewReader(stdin)
		var out, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &stderr
		err := cmd.Run()
		if cerr := consume(&out); cerr != nil {
			return stderr.Bytes(), cerr
		}
		return stderr.Bytes(), err
	}
	if script == listScript && h.failList {
		return []byte("simulated list failure"), fmt.Errorf("exit status 1")
	}
	if script == pullScript {
		names := strings.Split(strings.TrimSuffix(string(stdin), "\x00"), "\x00")
		h.pulled = append(h.pulled, names)
		if h.tarStream != nil {
			return nil, consume(bytes.NewReader(h.tarStream(names)))
		}
	}
	out, err := exporttest.Answer(root, script, stdin, h.tarExit)
	if err != nil {
		return nil, err
	}
	return nil, consume(bytes.NewReader(out))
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
