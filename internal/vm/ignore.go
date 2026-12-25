package vm

import (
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
	rules, err := hostexport.ReadRules(projectDir)
	if err != nil {
		return IgnoreMatcher{}, err
	}
	ignores := IgnoreMatcher{rules: rules}
	for _, rule := range rules {
		if strings.HasPrefix(rule, "!") {
			ignores.includes = append(ignores.includes, rule[1:])
		} else {
			ignores.excludes = append(ignores.excludes, rule)
		}
	}
	return ignores, nil
}
