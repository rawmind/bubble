package vm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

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

func hiddenTrackedPaths(dir string, matcher IgnoreMatcher) ([]byte, error) {
	if len(matcher.excludes) == 0 {
		return nil, nil
	}
	tracked, err := runHostGitTracked(dir)
	if err != nil {
		return nil, fmt.Errorf("bubble: error: could not list the tracked files of %s: %v", readout.Inline(dir), err)
	}
	empty, err := os.MkdirTemp("", "bubble-ignore-probe-")
	if err != nil {
		return nil, fmt.Errorf("bubble: error: could not work out which files .bubbleignore keeps out of %s: %w", readout.Inline(dir), err)
	}
	defer os.RemoveAll(empty)
	args := append([]string{"-a", "-n", "--out-format=%n"}, matcher.toRsyncArgs()...)
	listed, err := runRsyncList(append(args, dir+"/", empty+"/")...)
	if err != nil {
		detail := err.Error()
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok && len(exitErr.Stderr) > 0 {
			detail = lastLine(string(exitErr.Stderr))
		}
		return nil, fmt.Errorf("bubble: error: could not work out which files .bubbleignore keeps out of %s: %s", readout.Inline(dir), readout.Inline(detail))
	}
	copied := map[string]bool{}
	var nonASCII []string
	for _, line := range strings.Split(string(listed), "\n") {
		name := strings.TrimSuffix(unescapeRsyncName(line), "/")
		copied[name] = true
		if !isASCII(name) {
			nonASCII = append(nonASCII, name)
		}
	}
	var copiedFiles []os.FileInfo
	copiedFilesRead := false
	sameAsCopied := func(info os.FileInfo) bool {
		if !copiedFilesRead {
			copiedFilesRead = true
			for _, name := range nonASCII {
				if fi, err := os.Lstat(filepath.Join(dir, name)); err == nil {
					copiedFiles = append(copiedFiles, fi)
				}
			}
		}
		for _, fi := range copiedFiles {
			if os.SameFile(fi, info) {
				return true
			}
		}
		return false
	}
	seen := map[string]bool{}
	var hidden []byte
	for _, name := range strings.Split(string(tracked), "\x00") {
		if name == "" || seen[name] || strings.Contains(name, "\n") || copied[name] {
			continue
		}
		seen[name] = true
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		if !isASCII(name) && sameAsCopied(info) {
			continue
		}
		hidden = append(append(hidden, name...), 0)
	}
	return hidden, nil
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func hiddenListPath(cfg config.Config, addedName string) string {
	name := "main"
	if addedName != "" {
		name = "repo-" + strings.TrimSuffix(config.PatchFileName(addedName), ".patch")
	}
	return filepath.Join(cfg.SandboxDir, "hidden", name+".list")
}

func recordedHiddenPaths(cfg config.Config, addedName, dir string) ([]byte, error) {
	data, err := os.ReadFile(hiddenListPath(cfg, addedName))
	if err == nil {
		return data, nil
	}
	if !os.IsNotExist(err) {
		return nil, fmt.Errorf("bubble: error: could not read the list of files .bubbleignore kept out of the sandbox: %w", err)
	}
	matcher, err := readBubbleIgnore(dir)
	if err != nil {
		return nil, err
	}
	return hiddenTrackedPaths(dir, matcher)
}

func writeHiddenList(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("bubble: error: could not record the files .bubbleignore keeps out of the sandbox: %w", err)
	}
	if err := writePatchFile(path, data); err != nil {
		return fmt.Errorf("bubble: error: could not record the files .bubbleignore keeps out of the sandbox: %w", err)
	}
	return nil
}
