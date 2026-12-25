#!/bin/bash
set -um

pattern=${1:-TestIntegration_}
here=$(cd "$(dirname "$0")" && pwd)

listed=$(cd "$here/../.." && go test -tags integration ./tests/integration -list "$pattern") || {
  echo "$listed" >&2
  exit 1
}
tests=$(grep '^Test' <<<"$listed") || { echo "no integration test matches $pattern" >&2; exit 1; }
logs=$(mktemp -d "${TMPDIR:-/tmp}/bubble-it-logs.XXXXXX") || exit 1

names=() pids=()
start() {
  local name=$1 list=$2
  [ -n "$list" ] || return 0
  bash "$here/run-isolated.sh" "^($(paste -sd'|' - <<<"$list"))\$" >"$logs/$name.log" 2>&1 &
  names+=("$name")
  pids+=("$!")
}

stop() {
  trap '' INT TERM HUP
  kill -TERM "${pids[@]}" 2>/dev/null
  wait
  exit 1
}
trap stop INT TERM HUP

echo "logs: $logs"
start project "$(grep -v '^TestIntegration_Shared' <<<"$tests")"
start shared "$(grep '^TestIntegration_Shared' <<<"$tests")"

rc=0
for i in "${!pids[@]}"; do
  log=$logs/${names[$i]}.log
  if wait "${pids[$i]}"; then
    grep -E '^--- (PASS|SKIP)' "$log"
  else
    rc=1
    cat "$log"
  fi
done
echo "$(cat "$logs"/*.log | grep -c '^--- PASS') of $(grep -c . <<<"$tests") passed in $((SECONDS / 60))m$((SECONDS % 60))s"
exit "$rc"
