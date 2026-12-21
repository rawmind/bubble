package vm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

const stoppedRunsDir = "/run/bubble/stopped"

const startRunScript = `[ ! -e ` + stoppedRunsDir + `/"$1" ] || exit 130
shift
exec "$@"`

const removeRunScript = `name=$1$2
mkdir -p ` + stoppedRunsDir + ` && : > ` + stoppedRunsDir + `/"$name" || exit 1
find ` + stoppedRunsDir + ` -type f -mmin +60 -delete
pkill -KILL -f -- "[$1]$2"
for _ in 1 2 3 4 5 6 7 8 9 10; do
  nerdctl rm -f "$name" >/dev/null 2>&1
  if names=$(nerdctl ps -a --format '{{.Names}}') && ! printf '%s\n' "$names" | grep -qxF -- "$name"; then
    exit 0
  fi
  sleep 0.5
done
echo "the container is still listed" >&2
exit 1`

var (
	runCleanupTimeout = 30 * time.Second
	runClientWait     = 2 * time.Second
)

var errCleanupAborted = errors.New("stopped by a second signal")

func guardRunStart(args []string, containerName string) []string {
	guarded := append([]string{}, args[:3]...)
	guarded = append(guarded, "sudo", "sh", "-c", startRunScript, "bubble-start", containerName)
	return append(guarded, args[4:]...)
}

var runCleanupExec = func(ctx context.Context, vmName string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "limactl", append([]string{"shell", vmName, "--"}, args...)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	slog.Debug("exec", "argv", cmd.Args)
	return cmd.CombinedOutput()
}

func removeRunContainer(ctx context.Context, vmName, containerName string) error {
	out, err := runCleanupExec(ctx, vmName, "sudo", "sh", "-c", removeRunScript, "bubble-stop", containerName[:1], containerName[1:])
	if err != nil {
		slog.Debug("removing run container", "name", containerName, "err", err, "output", string(out))
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if detail := strings.TrimSpace(string(out)); detail != "" {
			return fmt.Errorf("%w: %s", err, detail)
		}
	}
	return err
}

func leftoverRunContainer(vmName, containerName string, err error) string {
	reason := err.Error()
	if errors.Is(err, context.DeadlineExceeded) {
		reason = "timed out"
	}
	return fmt.Sprintf("could not confirm that the sandbox container %s was removed (%s), so the command may still be running. Remove it with: limactl shell %s -- sudo nerdctl rm -f %s", containerName, reason, vmName, containerName)
}

func waitForRun(cmd *exec.Cmd, sigs <-chan os.Signal, vmName, containerName string, stderr io.Writer) error {
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	var interrupt os.Signal
	var runErr error
	select {
	case runErr = <-done:
	case interrupt = <-sigs:
		_ = cmd.Process.Kill()
		select {
		case <-done:
		case <-time.After(runClientWait):
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), runCleanupTimeout)
	defer cancel()
	cleaned := make(chan error, 1)
	go func() { cleaned <- removeRunContainer(ctx, vmName, containerName) }()

	var cleanupErr error
	for waiting := true; waiting; {
		select {
		case cleanupErr = <-cleaned:
			waiting = false
		case sig := <-sigs:
			if interrupt == nil {
				interrupt = sig
				continue
			}
			cancel()
			<-cleaned
			cleanupErr = errCleanupAborted
			waiting = false
		}
	}

	switch {
	case interrupt != nil && cleanupErr != nil:
		return fmt.Errorf("bubble: error: interrupted by %s; %s", interrupt, leftoverRunContainer(vmName, containerName, cleanupErr))
	case interrupt != nil:
		return fmt.Errorf("bubble: error: interrupted by %s; the sandbox container %s was removed", interrupt, containerName)
	case cleanupErr != nil:
		fmt.Fprintf(stderr, "bubble: warning: %s\n", leftoverRunContainer(vmName, containerName, cleanupErr))
	}
	return runErr
}
