package preflight

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// versionRe extracts the first X.Y.Z pattern from `limactl --version` output.
// Deliberately tolerant (not an exact-line match) so cosmetic changes to
// Lima's version string (casing, build metadata, dev/HEAD suffixes) don't
// break parsing — see RESEARCH.md Pitfall 3. Bounded (no nested
// quantifiers) so malformed/adversarial input degrades to a returned parse
// error, never a panic or catastrophic-backtracking hang (T-01-02).
var versionRe = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)

// limaVersion is a parsed major.minor.patch Lima version, compared
// numerically per component (never lexicographically as strings).
type limaVersion struct {
	major, minor, patch int
}

// minLimaVersion is the minimum Lima version bubble requires (ERR-02).
var minLimaVersion = limaVersion{0, 21, 0}

func (v limaVersion) String() string {
	return fmt.Sprintf("%d.%d.%d", v.major, v.minor, v.patch)
}

// LessThan reports whether v is strictly less than o, comparing
// major/minor/patch numerically and in order. Equal versions are never
// LessThan one another, so a >= gate (not a strict >) is satisfied by
// !v.LessThan(o).
func (v limaVersion) LessThan(o limaVersion) bool {
	if v.major != o.major {
		return v.major < o.major
	}
	if v.minor != o.minor {
		return v.minor < o.minor
	}
	return v.patch < o.patch
}

// parseLimaVersion extracts a major.minor.patch version from the output of
// `limactl --version` (e.g. "limactl version 2.1.4\n"). It never panics:
// empty, unparseable, non-numeric, or integer-overflowing component input
// all return a non-nil error.
func parseLimaVersion(output string) (limaVersion, error) {
	m := versionRe.FindStringSubmatch(output)
	if m == nil {
		return limaVersion{}, fmt.Errorf("no version found in %q", strings.TrimSpace(output))
	}

	major, err := strconv.Atoi(m[1])
	if err != nil {
		return limaVersion{}, fmt.Errorf("invalid major version component %q: %w", m[1], err)
	}
	minor, err := strconv.Atoi(m[2])
	if err != nil {
		return limaVersion{}, fmt.Errorf("invalid minor version component %q: %w", m[2], err)
	}
	patch, err := strconv.Atoi(m[3])
	if err != nil {
		return limaVersion{}, fmt.Errorf("invalid patch version component %q: %w", m[3], err)
	}

	return limaVersion{major: major, minor: minor, patch: patch}, nil
}
