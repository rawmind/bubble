// Package naming derives collision-safe, limactl-safe VM names for bubble
// sandboxes. Every name is a pure function of a project's absolute
// filesystem path — deterministic across repeated calls, and safe to pass
// directly as a limactl `--name=` argument (never via a shell string).
package naming

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// slugRe matches any run of characters outside [a-z0-9] so they can be
// collapsed into a single hyphen when building the human-readable slug
// segment of the name.
var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

// Name derives a collision-safe, shell-metacharacter-free VM name for the
// project at dir. dir is resolved to an absolute path before hashing, so
// relative and absolute inputs referring to the same directory produce the
// same output.
//
// Format: bubble-<basename-slug>-<full 64-char SHA256 hex digest of the
// absolute path>. The full (untruncated) digest maximizes collision-safety
// across projects that happen to share a basename.
func Name(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("bubble: error: could not resolve absolute path for %q: %w", dir, err)
	}

	base := filepath.Base(abs)
	slug := strings.Trim(slugRe.ReplaceAllString(strings.ToLower(base), "-"), "-")
	if slug == "" {
		slug = "project"
	}

	sum := sha256.Sum256([]byte(abs))
	digest := hex.EncodeToString(sum[:])

	return fmt.Sprintf("bubble-%s-%s", slug, digest), nil
}
