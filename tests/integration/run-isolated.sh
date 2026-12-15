#!/bin/bash
set -um

prefix=/tmp/bubble-it
min_free_mb=${BUBBLE_TEST_MIN_FREE_MB:-4096}
pattern=${1:-TestIntegration_}
root=$(cd "$(dirname "$0")/../.." && pwd)
unset LIMA_HOME

remove_home() {
  local dir=$1 vm left
  if [ -d "$dir/.lima" ]; then
    for vm in $(HOME=$dir limactl list -q 2>/dev/null); do
      HOME=$dir limactl delete --force "$vm" >/dev/null 2>&1
    done
    if ! left=$(HOME=$dir limactl list -q 2>/dev/null) || [ -n "$left" ]; then
      echo "could not delete the test VMs in $dir" >&2
      return 1
    fi
  fi
  rm -rf "$dir"
}

remove_stale_homes() {
  local dir pid rc=0
  for dir in "$prefix".*; do
    [ -d "$dir" ] && [ ! -L "$dir" ] && [ -O "$dir" ] && [ -f "$dir/runner.pid" ] || continue
    pid=$(cat "$dir/runner.pid")
    kill -0 "$pid" 2>/dev/null && continue
    echo "removing test VMs left by an earlier run: $dir"
    remove_home "$dir" || rc=1
  done
  return $rc
}

if [ "$pattern" = --clean ]; then
  remove_stale_homes
  exit
fi

command -v limactl >/dev/null || { echo "limactl not found; install Lima first" >&2; exit 1; }
remove_stale_homes

real_home=$HOME
GOCACHE=$(go env GOCACHE) GOMODCACHE=$(go env GOMODCACHE) GOPATH=$(go env GOPATH) GOENV=$(go env GOENV)
export GOCACHE GOMODCACHE GOPATH GOENV

test_home=$(mktemp -d "$prefix.XXXX") || exit 1
echo $$ > "$test_home/runner.pid"
job=

stop_tests() {
  [ -n "$job" ] || return 0
  kill -TERM -- "-$job" 2>/dev/null
  sleep 3
  kill -KILL -- "-$job" 2>/dev/null
}

finish() {
  local rc=$?
  trap - EXIT
  trap '' INT TERM HUP
  stop_tests
  remove_home "$test_home" || rc=1
  exit "$rc"
}
trap finish EXIT
trap 'exit 130' INT
trap 'exit 143' TERM HUP

mkdir -p "$real_home/Library/Caches/lima" "$test_home/Library/Caches"
ln -s "$real_home/Library/Caches/lima" "$test_home/Library/Caches/lima"

echo "test VMs use their own home: $test_home"
cd "$root" || exit 1
HOME=$test_home BUBBLE_TEST_REAL_VM=1 \
  go test -tags integration ./tests/integration -run "$pattern" -v -count=1 -timeout 110m &
job=$!

while kill -0 "$job" 2>/dev/null; do
  free_mb=$(df -m "$test_home" | awk 'NR==2 {print $4}')
  if [ "$free_mb" -lt "$min_free_mb" ]; then
    echo "stopping: only $free_mb MiB of disk space left (minimum $min_free_mb)" >&2
    exit 1
  fi
  sleep 5
done
wait "$job"
rc=$?
job=
exit "$rc"
