package vm

import (
	"strings"

	"bubble/internal/subprocess"
)

const stopLeftoverCopyScript = `dest=${1%/}
for _ in $(seq 50); do
  left=
  for pid in $(pgrep -f -- "--server"); do
    args=$(tr '\0' '\n' 2>/dev/null < "/proc/$pid/cmdline") || continue
    printf '%s\n' "$args" | grep -qxF -- --server || continue
    last=$(printf '%s\n' "$args" | tail -n 1)
    [ "${last%/}" = "$dest" ] || continue
    left="$left $pid"
    kill -KILL "$pid" 2>/dev/null
  done
  [ -n "$left" ] || exit 0
  sleep 0.1
done
echo "still running:$left" >&2
exit 1`

var stopLeftoverCopy = func(vmName, dest string) error {
	out, err := runShellExec(vmName, "sudo", "sh", "-c", stopLeftoverCopyScript, "bubble-stop-copy", strings.TrimSuffix(dest, "/"))
	if err != nil {
		return subprocess.WrapExitError("Failed to make sure that no earlier copy into the sandbox is still running", out, err)
	}
	return nil
}
