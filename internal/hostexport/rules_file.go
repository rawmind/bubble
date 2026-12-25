package hostexport

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func ReadRules(projectDir string) ([]string, error) {
	data, err := os.ReadFile(filepath.Join(projectDir, BubbleIgnoreFile))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("bubble: error: could not read .bubbleignore file: %w", err)
	}
	var rules []string
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			rules = append(rules, trimmed)
		}
	}
	return rules, nil
}
