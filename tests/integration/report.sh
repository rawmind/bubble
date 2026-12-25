#!/bin/bash
set -u

here=$(cd "$(dirname "$0")" && pwd)
cd "$here/../.." || exit 1
context="Integration tests (real VM)"
[ "$#" -eq 0 ] || context="Integration tests (real VM, selected)"

changes() { git status --porcelain --untracked-files=all; }

commit=$(git rev-parse HEAD) || exit 1
if [ -n "$(changes)" ]; then
  echo "commit or stash your changes first, so the result belongs to a commit" >&2
  exit 1
fi

report() {
  gh api "repos/{owner}/{repo}/statuses/$commit" -f state="$1" -f context="$context" -f description="$2" >/dev/null
}

if ! report pending "running on a Mac"; then
  echo "could not post to GitHub; push the commit and check gh auth status" >&2
  exit 1
fi

out=$(mktemp "${TMPDIR:-/tmp}/bubble-it-report.XXXXXX") || { report error "could not start"; exit 1; }
job=
stop() {
  trap '' INT TERM HUP
  [ -z "$job" ] || { kill -TERM "$job" 2>/dev/null; wait "$job"; }
  report error "stopped before the end"
  exit 1
}
trap stop INT TERM HUP

bash "$here/run-all.sh" "$@" > >(tee "$out") 2>&1 &
job=$!
wait "$job"
rc=$?
job=

summary=$(grep -E '^[0-9]+ of [0-9]+ passed in ' "$out" | tail -1)
if [ "$(git rev-parse HEAD)" != "$commit" ] || [ -n "$(changes)" ]; then
  state=error summary="the checkout changed during the run"
elif [ "$rc" -eq 0 ]; then
  state=success
else
  state=failure
fi
rm -f "$out"

if ! report "$state" "${summary:-the tests did not finish}"; then
  echo "could not post the result to GitHub" >&2
  exit 1
fi
echo "posted to $commit: $state, ${summary:-the tests did not finish}"
[ "$state" = success ]
