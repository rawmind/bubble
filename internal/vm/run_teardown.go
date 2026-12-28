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

	"bubble/internal/subprocess"
)

const stoppedRunsDir = "/run/bubble/stopped"

const memorySlice = "bubble.slice"

const limitMemoryScript = `total=$(awk '/^MemTotal:/ {print $2}' /proc/meminfo) && [ -n "$total" ] || exit 1
reserve=$((total / 10))
[ "$reserve" -ge 1048576 ] || reserve=1048576
limit=$((total - reserve))
[ "$limit" -ge $((total / 2)) ] || limit=$((total / 2))
if ! systemctl is-active --quiet systemd-oomd; then
  echo "bubble: setting up the memory watchdog in the VM (only once)..." >&2
  apt="timeout 120 env DEBIAN_FRONTEND=noninteractive apt-get -qq -o Acquire::http::Timeout=30 -o Acquire::https::Timeout=30 -o DPkg::Lock::Timeout=60"
  { $apt update && $apt install -y --no-install-recommends systemd-oomd && systemctl enable --now systemd-oomd; } >/dev/null 2>&1 </dev/null ||
    echo "bubble: warning: could not set up the memory watchdog, so a sandbox that runs out of memory may hang; bubble tries again at the next start" >&2
fi
systemctl set-property --runtime ` + memorySlice + ` MemoryMax="${limit}K" ManagedOOMMemoryPressure=kill ManagedOOMMemoryPressureLimit=50% ManagedOOMMemoryPressureDurationSec=10s </dev/null || {
  echo "bubble: error: could not limit the memory of the sandbox" >&2
  exit 1
}
`

const startRunScript = `[ ! -e ` + stoppedRunsDir + `/"$1" ] || exit 130
shift 3
` + limitMemoryScript + `exec nerdctl run --cgroup-parent ` + memorySlice + ` --memory "${limit}k" "$@"`

const removeRunScript = `name=$1$2
mkdir -p ` + stoppedRunsDir + ` && : > ` + stoppedRunsDir + `/"$name" || exit 1
find ` + stoppedRunsDir + ` -type f -mmin +60 -delete
gone=0
for _ in 1 2 3 4 5 6 7 8 9 10; do
  pkill -KILL -f -- "[$1]$2"
  stopped=$?
  nerdctl rm -f "$name" >/dev/null 2>&1
  if [ "$stopped" -le 1 ] && names=$(nerdctl ps -a --format '{{.Names}}') && ! printf '%s\n' "$names" | grep -qxF -- "$name"; then
    gone=$((gone + 1))
    [ "$gone" -lt 2 ] || exit 0
  else
    gone=0
  fi
  sleep 0.3
done
echo "the container is still listed, or the check failed" >&2
exit 1`

var (
	runCleanupTimeout = 30 * time.Second
	runClientWait     = 2 * time.Second
	runSignalGrace    = time.Second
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

type containerClient struct {
	wait        func() error
	kill        func()
	ended       func()
	trustsExit0 bool
}

func waitForRun(client containerClient, sigs <-chan os.Signal, vmName, containerName string, stderr io.Writer) error {
	done := make(chan error, 1)
	go func() { done <- client.wait() }()

	var interrupt os.Signal
	var interruptedAt time.Time
	var runErr error
	succeeded := false
	select {
	case runErr = <-done:
		succeeded = runErr == nil
	case interrupt = <-sigs:
		interruptedAt = time.Now()
		client.kill()
		select {
		case err := <-done:
			succeeded = err == nil
		case <-time.After(runClientWait):
		}
	}

	client.ended()
	if succeeded && client.trustsExit0 {
		return nil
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
				interruptedAt = time.Now()
				continue
			}
			if sig == syscall.SIGHUP || time.Since(interruptedAt) < runSignalGrace {
				continue
			}
			cancel()
			if cleanupErr = <-cleaned; cleanupErr != nil {
				cleanupErr = errCleanupAborted
			}
			waiting = false
		}
	}

	if succeeded {
		interrupt = nil
	}
	switch {
	case interrupt != nil && cleanupErr != nil:
		return &subprocess.InterruptedError{Signal: interrupt, Err: fmt.Errorf("bubble: error: interrupted by %s; %s", interrupt, leftoverRunContainer(vmName, containerName, cleanupErr))}
	case interrupt != nil:
		return &subprocess.InterruptedError{Signal: interrupt, Err: fmt.Errorf("bubble: error: interrupted by %s; the sandbox container %s was removed", interrupt, containerName)}
	case cleanupErr != nil:
		fmt.Fprintf(stderr, "bubble: warning: %s\n", leftoverRunContainer(vmName, containerName, cleanupErr))
	}
	return runErr
}
