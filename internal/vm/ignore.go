package vm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"bubble/internal/config"
	"bubble/internal/readout"
)

type IgnoreMatcher struct {
	excludes []string
	includes []string
}

func (im IgnoreMatcher) toRsyncArgs() []string {
	args := []string{}
	for _, i := range im.includes {
		args = append(args, "--include", i)
	}
	for _, e := range im.excludes {
		args = append(args, "--exclude", e)
	}
	return args
}

const BubbleIgnoreFileName = ".bubbleignore"

func readBubbleIgnore(projectDir string) (IgnoreMatcher, error) {
	data, err := os.ReadFile(filepath.Join(projectDir, BubbleIgnoreFileName))
	if err != nil {
		if os.IsNotExist(err) {
			return IgnoreMatcher{}, nil
		}
		return IgnoreMatcher{}, fmt.Errorf("bubble: error: could not read .bubbleignore file: %w", err)
	}

	var ignores IgnoreMatcher
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "!") {
			ignores.includes = append(ignores.includes, trimmed[1:])
		} else {
			ignores.excludes = append(ignores.excludes, trimmed)
		}
	}
	return ignores, nil
}

var runHostGitTracked = func(dir string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	if err := boundedCommand(ctx, "git", "-C", dir, "rev-parse", "--is-inside-work-tree").Run(); err != nil {
		return nil, nil
	}
	index, err := boundedCommand(ctx, "git", "-C", dir, "ls-files", "-z").Output()
	if err != nil {
		return nil, explainTimeout(ctx, defaultSubprocessTimeout, err)
	}
	head, err := boundedCommand(ctx, "git", "-C", dir, "ls-tree", "-r", "-z", "--name-only", "HEAD").Output()
	if err != nil {
		head = nil
	}
	return append(index, head...), nil
}

var runRsyncList = func(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	out, err := boundedCommand(ctx, "rsync", args...).Output()
	return out, explainTimeout(ctx, defaultSubprocessTimeout, err)
}

func unescapeRsyncName(name string) string {
	if !strings.Contains(name, "\\#") {
		return name
	}
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		if name[i] == '\\' && i+4 < len(name) && name[i+1] == '#' && isOctal(name[i+2]) && isOctal(name[i+3]) && isOctal(name[i+4]) {
			b.WriteByte((name[i+2]-'0')<<6 | (name[i+3]-'0')<<3 | (name[i+4] - '0'))
			i += 4
			continue
		}
		b.WriteByte(name[i])
	}
	return b.String()
}

func isOctal(c byte) bool {
	return c >= '0' && c <= '7'
}

type copyRecord struct {
	hidden []byte
	copied []byte
}

func probeCopy(dir string, matcher IgnoreMatcher) (copyRecord, error) {
	empty, err := os.MkdirTemp("", "bubble-ignore-probe-")
	if err != nil {
		return copyRecord{}, fmt.Errorf("bubble: error: could not work out which files the copy of %s takes: %w", readout.Inline(dir), err)
	}
	defer os.RemoveAll(empty)
	args := append([]string{"-a", "-n", "--out-format=%n"}, matcher.toRsyncArgs()...)
	listed, err := runRsyncList(append(args, dir+"/", empty+"/")...)
	if err != nil {
		detail := err.Error()
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok && len(exitErr.Stderr) > 0 {
			detail = lastLine(string(exitErr.Stderr))
		}
		return copyRecord{}, fmt.Errorf("bubble: error: could not work out which files the copy of %s takes: %s", readout.Inline(dir), readout.Inline(detail))
	}
	copied := map[string]bool{}
	var rec copyRecord
	for _, line := range strings.Split(string(listed), "\n") {
		name := strings.TrimSuffix(unescapeRsyncName(line), "/")
		if name == "" || name == "." || copied[name] {
			continue
		}
		copied[name] = true
		if name == ".git" || strings.HasPrefix(name, ".git/") {
			continue
		}
		rec.copied = append(append(rec.copied, name...), 0)
	}
	if len(matcher.excludes) == 0 {
		return rec, nil
	}
	tracked, err := runHostGitTracked(dir)
	if err != nil {
		return copyRecord{}, fmt.Errorf("bubble: error: could not list the tracked files of %s: %v", readout.Inline(dir), err)
	}
	var copiedIDs map[fileID]bool
	isCopiedFile := func(path string) bool {
		info, err := os.Lstat(path)
		if err != nil {
			return false
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Nlink > 1 && !info.IsDir() {
			return false
		}
		if copiedIDs == nil {
			copiedIDs = map[fileID]bool{}
			for name := range copied {
				if id, ok := fileIdentity(filepath.Join(dir, name)); ok {
					copiedIDs[id] = true
				}
			}
		}
		id, ok := fileIdentity(path)
		return ok && copiedIDs[id]
	}
	seen := map[string]bool{}
	for _, name := range strings.Split(string(tracked), "\x00") {
		if name == "" || seen[name] || copied[name] {
			continue
		}
		seen[name] = true
		if isCopiedFile(filepath.Join(dir, name)) {
			continue
		}
		rec.hidden = append(append(rec.hidden, name...), 0)
	}
	return rec, nil
}

func recordPaths(cfg config.Config, addedName string) (hidden, copied string) {
	name := "main"
	if addedName != "" {
		name = "repo-" + strings.TrimSuffix(config.PatchFileName(addedName), ".patch")
	}
	dir := filepath.Join(cfg.SandboxDir, "hidden")
	return filepath.Join(dir, name+".list"), filepath.Join(dir, name+".copied")
}

func removeCopyRecord(cfg config.Config, addedName string) error {
	hiddenPath, copiedPath := recordPaths(cfg, addedName)
	for _, path := range []string{hiddenPath, copiedPath} {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("bubble: error: could not clear the record of what the sandbox copy holds: %w", err)
		}
	}
	return nil
}

func writeCopyRecord(cfg config.Config, addedName string, rec copyRecord) error {
	hiddenPath, copiedPath := recordPaths(cfg, addedName)
	if err := writeHiddenList(hiddenPath, rec.hidden); err != nil {
		return err
	}
	return writeHiddenList(copiedPath, rec.copied)
}

func recordedCopy(cfg config.Config, addedName, dir string) (copyRecord, error) {
	hiddenPath, copiedPath := recordPaths(cfg, addedName)
	hidden, hErr := os.ReadFile(hiddenPath)
	copied, cErr := os.ReadFile(copiedPath)
	if hErr == nil && cErr == nil {
		return copyRecord{hidden: hidden, copied: copied}, nil
	}
	for _, err := range []error{hErr, cErr} {
		if err != nil && !os.IsNotExist(err) {
			return copyRecord{}, fmt.Errorf("bubble: error: could not read the record of what the sandbox copy holds: %w", err)
		}
	}
	matcher, err := readBubbleIgnore(dir)
	if err != nil {
		return copyRecord{}, err
	}
	return probeCopy(dir, matcher)
}

func writeHiddenList(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("bubble: error: could not record what the sandbox copy holds: %w", err)
	}
	if err := writePatchFile(path, data); err != nil {
		return fmt.Errorf("bubble: error: could not record what the sandbox copy holds: %w", err)
	}
	return nil
}
