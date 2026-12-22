package vm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"bubble/internal/config"
	"bubble/internal/readout"
	"bubble/internal/subprocess"
)

const jailMountPoint = "/w"
const jailStderrLimit = 64 << 10

var jailStepTimeout = defaultSubprocessTimeout

type jailSpec struct {
	vmName  string
	image   string
	label   string
	uid     string
	gid     string
	source  string
	timeout time.Duration
}

func newJailSpec(vmName string, cfg config.Config, source string) (jailSpec, error) {
	uid, gid, err := readRunUserIDs(cfg)
	if err != nil {
		return jailSpec{}, err
	}
	return jailSpec{
		vmName:  vmName,
		image:   imageTagFor(vmName, cfg),
		label:   cfg.Name,
		uid:     uid,
		gid:     gid,
		source:  source,
		timeout: jailStepTimeout,
	}, nil
}

func (j jailSpec) args(withStdin bool, script string) []string {
	secs := strconv.Itoa(int(j.timeout / time.Second))
	args := []string{
		"sudo", "nerdctl", "run", "--rm", "--pull", "never",
		"--runtime", sandboxRuntime,
		"--read-only",
		"--network", "none",
		"--cap-drop", "ALL",
		"--security-opt=" + sandboxSecurityOpt,
		"--user", j.uid + ":" + j.gid,
		"--label", exportLabelKey + "=" + j.label,
		"--mount", "type=bind,src=" + j.source + ",dst=" + jailMountPoint + ",ro",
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
		"-s", "KILL", secs, "sh", "-c", script,
	)
}

const jailSourceCheckScript = `set -u
src=$1 uid=$2 gid=$3
case "$src" in
  /*) ;;
  *) echo "bubble-jail: not absolute: $src"; exit 3 ;;
esac
if [ -L "$src" ] || [ ! -d "$src" ]; then echo "bubble-jail: not a real directory: $src"; exit 3; fi
p=$src
while :; do
  p=$(dirname -- "$p")
  if [ -L "$p" ]; then echo "bubble-jail: a parent is a symlink: $p"; exit 3; fi
  owner=$(stat -c %u -- "$p") || exit 3
  if [ "$owner" = "$uid" ]; then echo "bubble-jail: a parent belongs to the sandbox user: $p"; exit 3; fi
  if setpriv --reuid="$uid" --regid="$gid" --clear-groups test -w "$p"; then echo "bubble-jail: a parent is writable by the sandbox user: $p"; exit 3; fi
  [ "$p" = / ] && break
done
echo bubble-jail: ok
`

func checkJailSource(j jailSpec) error {
	out, err := runShellExec(j.vmName, "sudo", "sh", "-c", jailSourceCheckScript, "jail-check", j.source, j.uid, j.gid)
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

var runJailCommand = func(vmName string, stdin []byte, consume func(io.Reader) error, args ...string) ([]byte, error) {
	limit := jailStepTimeout + time.Minute
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := boundedCommand(ctx, "limactl", append([]string{"shell", "--workdir", "/", vmName, "--"}, args...)...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	stderr := &cappedBuffer{limit: jailStderrLimit}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	consumeErr := consume(stdout)
	if consumeErr != nil {
		cancel()
		_, _ = io.Copy(io.Discard, stdout)
	}
	waitErr := explainTimeout(ctx, limit, cmd.Wait())
	if consumeErr != nil {
		return stderr.buf.Bytes(), consumeErr
	}
	return stderr.buf.Bytes(), waitErr
}

var errJailFailed = errors.New("the read in the sandbox copy failed")

func runJail(j jailSpec, stdin []byte, script string, consume func(io.Reader) error) error {
	if err := checkJailSource(j); err != nil {
		return err
	}
	stderr, err := runJailCommand(j.vmName, stdin, consume, j.args(stdin != nil, script)...)
	if err == nil {
		return nil
	}
	var parseErr *listingError
	if errors.As(err, &parseErr) {
		return err
	}
	detail := strings.TrimSpace(readout.Inline(string(stderr)))
	if detail == "" {
		return fmt.Errorf("bubble: error: %w: %v", errJailFailed, err)
	}
	return fmt.Errorf("bubble: error: %w: %v: %s", errJailFailed, err, detail)
}
