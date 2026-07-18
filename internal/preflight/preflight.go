// Package preflight gates all Lima/limactl work behind a PATH presence
// check and a minimum-version check, so a missing or outdated limactl
// produces a clear, actionable error before any VM work is attempted
// (ERR-01, ERR-02). It never silently remediates (no auto brew install) —
// it only diagnoses and reports.
package preflight

import (
	"errors"
	"fmt"
	"os/exec"

	"bubble/internal/subprocess"
)

// lookPath and runVersion are overridable package-level vars so Check can
// be tested hermetically without depending on the test machine's actual
// limactl installation state.
var lookPath = exec.LookPath

var runVersion = func(path string) ([]byte, error) {
	return exec.Command(path, "--version").Output()
}

// Check verifies that limactl is present on PATH and that its version
// meets bubble's minimum requirement. It returns nil if both checks pass,
// or a "bubble: error: "-prefixed error describing exactly what failed and
// how to fix it.
func Check() error {
	path, err := lookPath("limactl")
	if err != nil {
		return errors.New("bubble: error: limactl not found — install Lima with `brew install lima`")
	}

	out, err := runVersion(path)
	if err != nil {
		return subprocess.WrapExitError("Failed to check limactl version", out, err)
	}

	ver, err := parseLimaVersion(string(out))
	if err != nil {
		return fmt.Errorf("bubble: error: could not parse limactl version output: %w", err)
	}

	if ver.LessThan(minLimaVersion) {
		return fmt.Errorf(
			"bubble: error: limactl %s found, but bubble requires >= %s — upgrade with `brew upgrade lima`",
			ver, minLimaVersion,
		)
	}

	return nil
}
