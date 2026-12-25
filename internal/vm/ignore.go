package vm

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"bubble/internal/hostexport"
)

type IgnoreMatcher struct {
	excludes []string
	includes []string
	rules    []string
}

func (im IgnoreMatcher) rulesInOrder() []string {
	return append([]string{}, im.rules...)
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

const BubbleIgnoreFileName = hostexport.BubbleIgnoreFile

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
		ignores.rules = append(ignores.rules, trimmed)
		if strings.HasPrefix(trimmed, "!") {
			ignores.includes = append(ignores.includes, trimmed[1:])
		} else {
			ignores.excludes = append(ignores.excludes, trimmed)
		}
	}
	return ignores, nil
}