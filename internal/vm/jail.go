package vm

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"bubble/internal/config"
	"bubble/internal/export"
	"bubble/internal/readout"
	"bubble/internal/subprocess"
)

const jailMountPoint = "/w"
const jailLabelKey = "bubble.jail"
const exportLabelKey = "bubble.export"
const jailStderrLimit = 64 << 10

var jailStepTimeout = defaultSubprocessTimeout
var jailHostGrace = time.Minute

type jailSpec struct {
	sandboxDir string
	guestHome  string
	vmName     string
	image      string
	label      string
	uid        string
	gid        string
	source     string
	timeout    time.Duration
}

func newJailSpec(vmName string, cfg config.Config, source string) (jailSpec, error) {
	if err := validateJailSource(source); err != nil {
		return jailSpec{}, err
	}
	rawUID, rawGID, err := readRunUserIDs(cfg)
	if err != nil {
		return jailSpec{}, err
	}
	uid, err := canonicalID(rawUID)
	if err != nil {
		return jailSpec{}, err
	}
	gid, err := canonicalID(rawGID)
	if err != nil {
		return jailSpec{}, err
	}
	if err := refuseRootRunUser(uid); err != nil {
		return jailSpec{}, err
	}
	guestHome, err := resolveGuestHome(vmName)
	if err != nil {
		return jailSpec{}, err
	}
	return jailSpec{
		sandboxDir: cfg.SandboxDir,
		guestHome:  guestHome,
		vmName:     vmName,
		image:      imageTagFor(vmName, cfg),
		label:      cfg.Name,
		uid:        uid,
		gid:        gid,
		source:     source,
		timeout:    jailStepTimeout,
	}, nil
}

func copyReader(lock workspaceLock, vmName string, cfg config.Config, source string) export.Reader {
	spec := sync.OnceValues(func() (jailSpec, error) { return newJailSpec(vmName, cfg, source) })
	return func(stdin []byte, script string, consume func(io.Reader) error) error {
		j, err := spec()
		if err != nil {
			return err
		}
		return runJail(lock, j, stdin, script, consume)
	}
}

func canonicalID(id string) (string, error) {
	n, err := strconv.ParseUint(id, 10, 32)
	if err != nil {
		return "", fmt.Errorf("bubble: error: the cached sandbox user ID %q is not a number; run `bubble shell` to rebuild the image", id)
	}
	return strconv.FormatUint(n, 10), nil
}

func refuseRootRunUser(uid string) error {
	if uid == "0" {
		return fmt.Errorf("bubble: error: refusing to read the sandbox copy: the sandbox user is root, so the copy's folders cannot be told apart from the VM's")
	}
	return nil
}

func validateJailSource(source string) error {
	if !strings.HasPrefix(source, "/") || source == "/" || path.Clean(source) != source || strings.ContainsAny(source, ",\x00\n") {
		return fmt.Errorf("bubble: error: refusing to read the sandbox copy at %q: not a clean absolute path without commas", source)
	}
	return nil
}

func (j jailSpec) timeoutSeconds() int {
	secs := int((j.timeout + time.Second - 1) / time.Second)
	if secs < 1 {
		secs = 1
	}
	return secs
}

func newJailName() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "bubble-jail-" + hex.EncodeToString(b), nil
}

func (j jailSpec) args(name string, withStdin bool, script string) []string {
	args := []string{
		"sudo", "nerdctl", "run", "--rm", "--pull", "never",
		"--name", name,
		"--label", jailLabelKey + "=" + j.label,
		"--runtime", sandboxRuntime,
		"--read-only",
		"--network", "none",
		"--cap-drop", "ALL",
		"--security-opt=" + sandboxSecurityOpt,
		"--user", j.uid + ":" + j.gid,
		"--label", exportLabelKey + "=" + j.label,
		"--mount", "type=bind,src=" + j.source + ",dst=" + jailMountPoint + ",ro,bind-nonrecursive=true",
		"--workdir", jailMountPoint,
		"--env", "LC_ALL=C",
		"--env", "TZ=UTC",
	}
	if withStdin {
		args = append(args, "-i")
	}
	return append(args,
		"--entrypoint", "timeout",
		j.image,
		"-s", "KILL", strconv.Itoa(j.timeoutSeconds()), "sh", "-c", script,
	)
}

const jailSourceCheckScript = `set -u
src=$1 uid=$2 home=$3
case "$src" in
  /*) ;;
  *) echo "bubble-jail: not absolute: $src"; exit 3 ;;
esac
if [ -L "$src" ] || [ ! -d "$src" ]; then echo "bubble-jail: not a real directory: $src"; exit 3; fi
parents=
p=$src
while [ "$p" != / ]; do
  p=$(dirname -- "$p") || exit 3
  if [ -L "$p" ]; then echo "bubble-jail: a parent is a symlink: $p"; exit 3; fi
  parents="$p
$parents"
done
home_owner=
if [ -d "$home" ] && [ ! -L "$home" ]; then
  info=$(ls -ldn -- "$home") || { echo "bubble-jail: cannot inspect the VM user's home: $home"; exit 3; }
  set -f
  set -- $info
  set +f
  home_owner=$3
fi
IFS='
'
set -f
for p in $parents; do
  info=$(ls -ldn -- "$p") || { echo "bubble-jail: cannot inspect a parent: $p"; exit 3; }
  IFS=' '
  set -- $info
  IFS='
'
  perms=$1 owner=$3
  case "$p" in
    "$home"|"$home"/*)
      if [ -n "$home_owner" ] && [ "$owner" != "$uid" ] && [ "$owner" = "$home_owner" ]; then
        case "$perms" in
          d????w*|d???????w*)
            chmod go-w "$p" || { echo "bubble-jail: cannot remove group and other write from: $p"; exit 3; }
            info=$(ls -ldn -- "$p") || exit 3
            IFS=' '
            set -- $info
            IFS='
'
            perms=$1 owner=$3
            ;;
        esac
      fi
      ;;
  esac
  if [ "$owner" = "$uid" ]; then echo "bubble-jail: a parent belongs to the sandbox user: $p (the sandbox user must not share a user ID with the VM user or root)"; exit 3; fi
  case "$perms" in
    d????w*|d???????w*) echo "bubble-jail: a parent is writable by its group or by others: $p"; exit 3 ;;
    *+) echo "bubble-jail: a parent has an access control list: $p"; exit 3 ;;
    d*) ;;
    *) echo "bubble-jail: cannot read the mode of a parent: $p"; exit 3 ;;
  esac
done
echo bubble-jail: ok
`

func checkJailSource(j jailSpec) error {
	if err := validateJailSource(j.source); err != nil {
		return err
	}
	if !strings.HasPrefix(j.guestHome, "/") || path.Clean(j.guestHome) != j.guestHome {
		return fmt.Errorf("bubble: error: refusing to read the sandbox copy: the VM user's home %q is not a clean absolute path", j.guestHome)
	}
	out, err := runShellExec(j.vmName, "sudo", "sh", "-c", jailSourceCheckScript, "jail-check", j.source, j.uid, j.guestHome)
	answer := strings.TrimSpace(string(out))
	if err == nil && strings.HasSuffix(answer, "bubble-jail: ok") {
		return nil
	}
	if i := strings.LastIndex(answer, "bubble-jail: "); i >= 0 {
		return fmt.Errorf("bubble: error: refusing to read the sandbox copy at %s: %s", readout.Inline(j.source), readout.Inline(strings.TrimPrefix(answer[i:], "bubble-jail: ")))
	}
	if err == nil {
		return fmt.Errorf("bubble: error: refusing to read the sandbox copy at %s: the check gave no answer", readout.Inline(j.source))
	}
	return subprocess.WrapExitError("Failed to check the sandbox copy before reading it", out, err)
}

type cappedBuffer struct {
	buf      bytes.Buffer
	limit    int
	exceeded bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.exceeded || c.buf.Len()+len(p) > c.limit {
		c.exceeded = true
		return len(p), nil
	}
	return c.buf.Write(p)
}

var jailCommand = func(ctx context.Context, vmName string, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, "limactl", append([]string{"shell", "--workdir", "/", vmName, "--"}, args...)...)
}

var errJailTimeout = errors.New("timed out")
var errJailKilled = errors.New("was killed")
var errJailInterrupted = errors.New("was interrupted")

var runJailCommand = func(vmName string, timeout time.Duration, stdin []byte, consume func(io.Reader) error, args ...string) ([]byte, error) {
	limit := timeout + jailHostGrace
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := jailCommand(ctx, vmName, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = outputWaitDelay
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	stderr := &cappedBuffer{limit: jailStderrLimit}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = stdout.Close() })
	defer stop()
	var interrupted atomic.Bool
	go func() {
		select {
		case <-signals:
			interrupted.Store(true)
			cancel()
		case <-ctx.Done():
		}
	}()
	consumeErr := consume(stdout)
	if consumeErr != nil {
		cancel()
	}
	_ = stdout.Close()
	waitErr := cmd.Wait()
	if errors.Is(waitErr, exec.ErrWaitDelay) {
		waitErr = nil
	}
	select {
	case <-signals:
		interrupted.Store(true)
	default:
	}
	if interrupted.Load() {
		return stderr.buf.Bytes(), errJailInterrupted
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return stderr.buf.Bytes(), fmt.Errorf("%w after %s", errJailTimeout, limit)
	}
	if exitedByKill(waitErr) {
		return stderr.buf.Bytes(), fmt.Errorf("%w (exit 137), most likely by its time limit of %s, or for lack of memory", errJailKilled, timeout)
	}
	if consumeErr != nil {
		var exitErr *exec.ExitError
		if errors.Is(consumeErr, export.ErrListCutOff) && errors.As(waitErr, &exitErr) {
			return stderr.buf.Bytes(), waitErr
		}
		return stderr.buf.Bytes(), consumeErr
	}
	return stderr.buf.Bytes(), waitErr
}

func exitedByKill(err error) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() == 128+int(syscall.SIGKILL)
}

var errJailFailed = errors.New("the read in the sandbox copy failed")

const jailRemoveScript = `ids=$(nerdctl ps -aq --filter "$1") || exit 1
[ -z "$ids" ] && exit 0
err=$(nerdctl rm -f $ids 2>&1) && exit 0
for wait in 1 1 1; do
  left=$(nerdctl ps -aq --filter "$1") || exit 1
  [ -z "$left" ] && exit 0
  sleep "$wait"
done
printf '%s\n' "$err"
exit 1`

func removeJails(vmName, filter string) error {
	if out, err := runShellExec(vmName, "sudo", "sh", "-c", jailRemoveScript, "jail-rm", filter); err != nil {
		return subprocess.WrapExitError("Failed to remove a leftover export reader in the sandbox VM", out, err)
	}
	return nil
}

func runJail(lock workspaceLock, j jailSpec, stdin []byte, script string, consume func(io.Reader) error) error {
	if !lock.heldFor(j.sandboxDir) {
		return fmt.Errorf("bubble: internal error: reading the sandbox copy needs this project's workspace lock")
	}
	if err := checkJailSource(j); err != nil {
		return err
	}
	if err := removeJails(j.vmName, "label="+jailLabelKey+"="+j.label); err != nil {
		return err
	}
	name, err := newJailName()
	if err != nil {
		return err
	}
	stderr, err := runJailCommand(j.vmName, time.Duration(j.timeoutSeconds())*time.Second, stdin, consume, j.args(name, stdin != nil, script)...)
	if err == nil {
		return nil
	}
	_ = removeJails(j.vmName, "name="+name)
	if errors.Is(err, errJailTimeout) || errors.Is(err, errJailKilled) || errors.Is(err, errJailInterrupted) {
		return fmt.Errorf("bubble: error: %w: %w", errJailFailed, err)
	}
	var parseErr *export.ListingError
	if errors.As(err, &parseErr) {
		slog.Debug("reading the sandbox copy failed", "err", err, "stderr", string(stderr))
		return err
	}
	detail := strings.TrimSpace(readout.Inline(string(stderr)))
	if detail == "" {
		return fmt.Errorf("bubble: error: %w: %v", errJailFailed, err)
	}
	return fmt.Errorf("bubble: error: %w: %v: %s", errJailFailed, err, detail)
}
