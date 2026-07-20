package preflight

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var versionRe = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)

type limaVersion struct {
	major, minor, patch int
}

var minLimaVersion = limaVersion{0, 21, 0}

func (v limaVersion) String() string {
	return fmt.Sprintf("%d.%d.%d", v.major, v.minor, v.patch)
}

func (v limaVersion) LessThan(o limaVersion) bool {
	if v.major != o.major {
		return v.major < o.major
	}
	if v.minor != o.minor {
		return v.minor < o.minor
	}
	return v.patch < o.patch
}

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
