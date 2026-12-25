package vm

import (
	"archive/tar"
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/copyrecord"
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
	var out bytes.Buffer
	if h.gnuPath != "" {
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Dir = root
		cmd.Env = []string{"PATH=" + h.gnuPath + ":/usr/bin:/bin", "LC_ALL=C", "TZ=UTC"}
		cmd.Stdin = bytes.NewReader(stdin)
		var stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &stderr
		err := cmd.Run()
		if cerr := consume(&out); cerr != nil {
			return stderr.Bytes(), cerr
		}
		return stderr.Bytes(), err
	}
	switch script {
	case listScript:
		if h.failList {
			return []byte("simulated list failure"), fmt.Errorf("exit status 1")
		}
		harnessList(root, &out)
	case secondLookScript:
		harnessSecondLook(root, stdin, &out)
	case parentsScript:
		harnessParents(root, stdin, &out)
	case pullScript:
		names := strings.Split(strings.TrimSuffix(string(stdin), "\x00"), "\x00")
		h.pulled = append(h.pulled, names)
		if h.tarStream != nil {
			out.Write(h.tarStream(names))
		} else {
			h.harnessTar(root, stdin, &out)
		}
	default:
		return nil, fmt.Errorf("unexpected jail script %q", script)
	}
	return nil, consume(&out)
}

func kindOf(m fs.FileMode) byte {
	switch {
	case m.IsRegular():
		return 'f'
	case m.IsDir():
		return 'd'
	case m&fs.ModeSymlink != 0:
		return 'l'
	case m&fs.ModeNamedPipe != 0:
		return 'p'
	case m&fs.ModeSocket != 0:
		return 's'
	case m&fs.ModeCharDevice != 0:
		return 'c'
	default:
		return 'b'
	}
}

func harnessList(root string, out *bytes.Buffer) {
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == root {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if d.Name() == ".git" {
			fmt.Fprintf(out, "g 0 0 0 0 %s\x00", rel)
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		kind := kindOf(info.Mode())
		if kind == 'f' && syscall.Access(p, 4) != nil {
			kind = 'u'
		}
		harnessRecord(out, kind, info, rel)
		return nil
	})
	out.WriteString("end 0\x00")
}

func harnessRecord(out *bytes.Buffer, kind byte, info fs.FileInfo, name string) {
	m, c := statTimes(info)
	fmt.Fprintf(out, "%c %o %d %s %s %s\x00", kind, uint32(info.Mode().Perm()), info.Size(), m, c, name)
}

func harnessParents(root string, stdin []byte, out *bytes.Buffer) {
	end := 0
	for _, name := range strings.Split(strings.TrimSuffix(string(stdin), "\x00"), "\x00") {
		info, err := os.Lstat(filepath.Join(root, name))
		if err != nil {
			end = 123
			continue
		}
		harnessRecord(out, kindOf(info.Mode()), info, name)
	}
	fmt.Fprintf(out, "end %d\x00", end)
}

func caseSensitiveLstat(root, name string) (fs.FileInfo, error) {
	dir := root
	for _, part := range strings.Split(name, "/") {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		found := false
		for _, e := range entries {
			if e.Name() == part {
				found = true
				break
			}
		}
		if !found {
			return nil, fs.ErrNotExist
		}
		next := filepath.Join(dir, part)
		if next != filepath.Join(root, name) {
			if info, err := os.Lstat(next); err != nil || !info.IsDir() {
				return nil, fs.ErrNotExist
			}
		}
		dir = next
	}
	return os.Lstat(dir)
}

func harnessSecondLook(root string, stdin []byte, out *bytes.Buffer) {
	for _, name := range strings.Split(strings.TrimSuffix(string(stdin), "\x00"), "\x00") {
		info, err := caseSensitiveLstat(root, strings.TrimPrefix(name, "./"))
		switch {
		case err != nil:
			out.WriteByte('x')
		case info.Mode()&fs.ModeSymlink != 0:
			out.WriteByte('l')
		case info.Mode().IsRegular():
			out.WriteByte('f')
		case info.IsDir():
			out.WriteByte('d')
		default:
			out.WriteByte('o')
		}
	}
	out.WriteString(" end 0")
}

func (h *exportHarness) harnessTar(root string, stdin []byte, out *bytes.Buffer) {
	tw := tar.NewWriter(out)
	exit := h.tarExit
	for _, name := range strings.Split(strings.TrimSuffix(string(stdin), "\x00"), "\x00") {
		p := filepath.Join(root, strings.TrimPrefix(name, "./"))
		info, err := caseSensitiveLstat(root, strings.TrimPrefix(name, "./"))
		if err != nil {
			exit = 2
			continue
		}
		hdr := &tar.Header{Name: name, Mode: int64(info.Mode().Perm()), ModTime: info.ModTime()}
		switch {
		case info.Mode().IsRegular():
			data, err := os.ReadFile(p)
			if err != nil {
				exit = 2
				continue
			}
			hdr.Typeflag, hdr.Size = tar.TypeReg, int64(len(data))
			_ = tw.WriteHeader(hdr)
			_, _ = tw.Write(data)
		case info.Mode()&fs.ModeSymlink != 0:
			target, _ := os.Readlink(p)
			hdr.Typeflag, hdr.Linkname = tar.TypeSymlink, target
			_ = tw.WriteHeader(hdr)
		case info.IsDir():
			hdr.Typeflag = tar.TypeDir
			_ = tw.WriteHeader(hdr)
		}
	}
	_ = tw.Close()
	out.Write(make([]byte, 1024))
	fmt.Fprintf(out, "bubble-tar-end %d\n", exit)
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
