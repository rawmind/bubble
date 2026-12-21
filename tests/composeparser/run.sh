#!/bin/bash
set -euo pipefail

count=${1:-100000}
seed=${2:-$RANDOM}
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
dir=$(mktemp -d "${TMPDIR:-/tmp}/bubble-compose-parser.XXXXXX")
trap 'rm -rf "$dir"' EXIT

cd "$here"
tested=$(go list -m -f '{{.Version}}' github.com/containerd/nerdctl/v2)
if command -v limactl >/dev/null; then
  shipped=$(limactl info 2>/dev/null | grep -oE 'nerdctl-full-[0-9.]+-' | head -1 | sed -E 's/nerdctl-full-(.*)-/v\1/' || true)
  if [ -n "$shipped" ] && [ "$shipped" != "$tested" ]; then
    echo "warning: comparing with nerdctl $tested, but Lima installs $shipped; see tests/composeparser/README.md" >&2
  fi
fi
echo "nerdctl $tested, $count files, seed $seed"

go test . >"$dir/self-test.log" 2>&1 || { cat "$dir/self-test.log" >&2; exit 1; }
go build -o "$dir/composeparser" .
"$dir/composeparser" -dir "$dir" -seed "$seed" -count "$count" generate
cd "$root"
BUBBLE_COMPOSE_CASES=$dir go test ./internal/vm -run '^TestComposeParserCases$' -count=1 >"$dir/bubble.log" 2>&1 || { cat "$dir/bubble.log" >&2; exit 1; }
"$dir/composeparser" -dir "$dir" compare
