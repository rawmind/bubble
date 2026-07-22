package naming

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)
const digestLen = 16
const maxSlugLen = 20

func NameWithPostfix(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("bubble: error: could not resolve absolute path for %q: %w", dir, err)
	}

	base := filepath.Base(abs)
	slug := strings.Trim(slugRe.ReplaceAllString(strings.ToLower(base), "-"), "-")
	if slug == "" {
		slug = "project"
	}
	if len(slug) > maxSlugLen {
		slug = strings.TrimRight(slug[:maxSlugLen], "-")
		if slug == "" {
			slug = "project"
		}
	}

	sum := sha256.Sum256([]byte(abs))
	digest := hex.EncodeToString(sum[:])[:digestLen]

	return fmt.Sprintf("bubble-%s-%s", slug, digest), nil
}
