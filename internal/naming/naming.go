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

// digestLen is the number of leading hex characters kept from the SHA256
// digest (D-01). A full 64-char digest, combined with an uncapped slug,
// risks exceeding macOS's sockaddr_un.sun_path limit once the name is used
// to build ~/.lima/<name>/ssh.sock. 16 hex chars accepts a 2^64 collision
// space, which is more than sufficient for a local dev tool.
const digestLen = 16

// maxSlugLen is the maximum number of characters kept from the slugified
// basename (D-02), so total VM name length stays predictable regardless of
// how deeply nested or long the project directory name is.
const maxSlugLen = 20

// Name derives a collision-safe, shell-metacharacter-free VM name for the
// project at dir. dir is resolved to an absolute path before hashing, so
// relative and absolute inputs referring to the same directory produce the
// same output.
//
// Format: bubble-<basename-slug, capped at maxSlugLen>-<digestLen-char
// SHA256 hex digest prefix of the absolute path>. Per D-01/D-02, the digest
// is truncated to digestLen hex characters and the slug is capped at
// maxSlugLen characters so the resulting name stays well within macOS's
// sockaddr_un.sun_path limit when used to build ~/.lima/<name>/ssh.sock.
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
