package vm

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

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

var runHostGitLsFiles = func(dir string) ([]byte, error) {
	return exec.Command("git", "-C", dir, "ls-files", "-z").Output()
}

var runRsyncList = func(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	cmd := boundedCommand(ctx, "rsync", args...)
	out, err := cmd.Output()
	return out, explainTimeout(ctx, defaultSubprocessTimeout, err)
}

func hiddenTrackedPaths(dir string) ([]byte, error) {
	matcher, err := readBubbleIgnore(dir)
	if err != nil {
		return nil, err
	}
	if len(matcher.excludes) == 0 {
		return nil, nil
	}
	tracked, err := runHostGitLsFiles(dir)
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
		return nil, fmt.Errorf("bubble: error: could not work out which files .bubbleignore keeps out of %s: %v", readout.Inline(dir), err)
	}
	copied := map[string]bool{}
	for _, line := range strings.Split(string(listed), "\n") {
		copied[strings.TrimSuffix(line, "/")] = true
	}
	var hidden []string
	for _, name := range strings.Split(string(tracked), "\x00") {
		if name == "" || strings.Contains(name, "\n") || copied[name] {
			continue
		}
		hidden = append(hidden, name)
	}
	if len(hidden) == 0 {
		return nil, nil
	}
	return []byte(strings.Join(hidden, "\n") + "\n"), nil
}
