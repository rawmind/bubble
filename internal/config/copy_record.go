package config

import (
	"path/filepath"
	"strings"
)

func CopyRecordKey(addedName string) string {
	if addedName == "" {
		return "main"
	}
	return "repo-" + strings.TrimSuffix(PatchFileName(addedName), ".patch")
}

func (c Config) CopyRecordDir(key string) string {
	return filepath.Join(c.SandboxDir, "base", key)
}
