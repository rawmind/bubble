package preflight

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"

	"bubble/internal/subprocess"
)

var lookPath = exec.LookPath
var versionTimeout = 30 * time.Second

var runVersion = func(path string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), versionTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil && ctx.Err() != nil {
		return nil, fmt.Errorf("limactl did not answer within %s", versionTimeout)
	}
	return out, err
}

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
