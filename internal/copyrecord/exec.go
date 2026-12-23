package copyrecord

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

var (
	commandTimeout  = 8 * time.Minute
	outputWaitDelay = 2 * time.Second
)

func boundedCommand(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = outputWaitDelay
	return cmd
}

func explainTimeout(ctx context.Context, limit time.Duration, err error) error {
	if errors.Is(err, exec.ErrWaitDelay) {
		return nil
	}
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("did not finish within %s, so bubble stopped waiting", limit)
	}
	return err
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}
