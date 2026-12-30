#!/bin/bash
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
built=$root/bin/bubble

usage() {
  cat <<'U'
Usage: scripts/use.sh [dev|brew|status]

  dev     build this copy of the repo and make "bubble" run it
  brew    make "bubble" run the version installed with Homebrew again
  status  show which version "bubble" runs (default)
U
}

fail() {
  echo "error: $*" >&2
  exit 1
}

status() {
  local target found
  if [ ! -e "$link" ]; then
    if [ -L "$link" ]; then
      fail "$link points to $(readlink "$link"), which is missing; run scripts/use.sh dev or scripts/use.sh brew"
    fi
    fail "there is no bubble in $prefix/bin; run scripts/use.sh dev or scripts/use.sh brew"
  fi
  target=$(readlink "$link" || true)
  case $target in
    */Cellar/bubble/*) echo "brew: $("$link" --version)" ;;
    */bin/bubble) echo "dev: $("$link" --version)"; echo "from $target" ;;
    *) echo "unknown: $link was not made by Homebrew or this script" ;;
  esac
  found=$(command -v bubble || true)
  [ "$found" = "$link" ] || echo "warning: your shell runs ${found:-no bubble} instead of $link; check your PATH" >&2
}

require_replaceable() {
  [ -L "$link" ] || [ ! -e "$link" ] || fail "$link is a file, not a link, so it is left alone"
  case $(readlink "$link" || true) in
    "" | */Cellar/bubble/* | */bin/bubble) ;;
    *) fail "$link was not made by Homebrew or this script, so it is left alone" ;;
  esac
}

[ $# -le 1 ] || { usage >&2; exit 2; }
case ${1:-status} in
  dev | brew | status) ;;
  -h | --help) usage; exit ;;
  *) usage >&2; exit 2 ;;
esac

command -v brew >/dev/null || fail "Homebrew not found"
prefix=$(brew --prefix)
link=$prefix/bin/bubble

case ${1:-status} in
  dev)
    require_replaceable
    make -C "$root" build BIN_DIR="$root/bin" BINARY=bubble
    ln -sfn "$built" "$link"
    ;;
  brew)
    [ -x "$prefix/opt/bubble/bin/bubble" ] || fail "bubble is not installed with Homebrew; run: brew install rawmind/tap/bubble"
    require_replaceable
    case $(readlink "$link" || true) in
      */Cellar/bubble/*) ;;
      *)
        rm -f "$link"
        brew unlink bubble >/dev/null
        brew link bubble >/dev/null
        ;;
    esac
    ;;
esac
status
