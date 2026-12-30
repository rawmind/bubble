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

names=() pids=() seen=()
total=$(grep -c . <<<"$tests") finished=0
start() {
  local name=$1 list=$2
  [ -n "$list" ] || return 0
  bash "$here/run-isolated.sh" "^($(paste -sd'|' - <<<"$list"))\$" >"$logs/$name.log" 2>&1 &
  names+=("$name")
  pids+=("$!")
  seen+=(0)
}

report() {
  local i line
  for i in "${!names[@]}"; do
    while IFS= read -r line; do
      seen[$i]=$((seen[i] + 1))
      finished=$((finished + 1))
      echo "[$finished/$total] ${line#--- }"
    done < <(grep -E '^--- (PASS|FAIL|SKIP)' "$logs/${names[$i]}.log" 2>/dev/null | tail -n "+$((seen[i] + 1))")
  done
}

stop() {
  trap '' INT TERM HUP
  kill -TERM "${pids[@]}" 2>/dev/null
  wait
  exit 1
}
trap stop INT TERM HUP

echo "logs: $logs"
second='^TestIntegration_(Shared|DestroyLeftover|Stuck|StatusStops|FailedSetup)'
start first "$(grep -Ev "$second" <<<"$tests")"
start second "$(grep -E "$second" <<<"$tests")"

mkfifo "$logs/pause" && exec 3<>"$logs/pause" || stop
while [ -n "$(jobs -rp)" ]; do
  read -r -t 2 -u 3
  report
done
report

rc=0
for i in "${!pids[@]}"; do
  log=$logs/${names[$i]}.log
  if ! wait "${pids[$i]}"; then
    rc=1
    cat "$log"
  fi
done
echo "$(cat "$logs"/*.log | grep -c '^--- PASS') of $total passed in $((SECONDS / 60))m$((SECONDS % 60))s"
exit "$rc"
