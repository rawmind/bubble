#!/usr/bin/env bash
set -euo pipefail

die() { printf 'install: %s\n' "$*" >&2; exit 2; }

usage() {
  cat >&2 <<'EOF'
usage: skills/claude/install.sh [--dest <dir>] [--settings <file> | --no-settings]

Installs the bubble-handoff Claude Code skill.

  --dest <dir>        install location (default: ~/.claude/skills/bubble-handoff)
  --settings <file>   Claude Code settings file to add the permission rules to
                      (default: ~/.claude/settings.json)
  --no-settings       do not touch any settings file; print the rules instead
EOF
  exit 2
}

src="$(cd "$(dirname "$0")" && pwd -P)/bubble-handoff"
dest="$HOME/.claude/skills/bubble-handoff"
settings="$HOME/.claude/settings.json"
write_settings=1

while [ $# -gt 0 ]; do
  case "$1" in
    --dest) [ $# -ge 2 ] || usage; dest=$2; shift 2 ;;
    --settings) [ $# -ge 2 ] || usage; settings=$2; shift 2 ;;
    --no-settings) write_settings=""; shift ;;
    -h|--help) usage ;;
    *) usage ;;
  esac
done

[ -f "$src/SKILL.md" ] || die "skill source not found at $src"
case "$dest" in
  /*) ;;
  *) dest="$(pwd -P)/$dest" ;;
esac
case "$dest" in
  *[!A-Za-z0-9._/-]*) die "install path may only contain [A-Za-z0-9._/-] so permission rules match it literally: $dest" ;;
esac
[ "$(basename "$dest")" = "bubble-handoff" ] || die "install directory must be named bubble-handoff: $dest"
if [ -L "$dest" ]; then
  die "$dest is a symlink; remove it first"
fi
if [ -e "$dest" ] && [ ! -f "$dest/SKILL.md" ]; then
  die "$dest exists and is not a bubble-handoff install; refusing to replace it"
fi

parent=$(dirname "$dest")
mkdir -p "$parent"
stage=$(mktemp -d "$parent/.bubble-handoff.XXXXXX")
trap 'rm -rf "$stage"' EXIT

cp -R "$src/." "$stage/"
sed "s#@SKILL_DIR@#$dest#g" "$src/SKILL.md" >"$stage/SKILL.md"
chmod 0755 "$stage/bin/handoff"
chmod 0755 "$stage"

if [ -e "$dest" ]; then
  rm -rf "$dest"
fi
mv "$stage" "$dest"
trap - EXIT
echo "installed $dest"

h="$dest/bin/handoff"
allow=("Bash($h status)" "Bash($h preflight *)" "Bash($h probe *)" "Bash($h export *)" "Bash($h auto-apply *)")
ask=("Bash($h rebuild *)" "Bash($h run *)" "Bash($h apply *)")
deny=("Edit(/$dest/**)")

if [ -z "$write_settings" ]; then
  echo
  echo "add these to permissions in your Claude Code settings:"
  printf '  allow: %s\n' "${allow[@]}"
  printf '  ask:   %s\n' "${ask[@]}"
  printf '  deny:  %s\n' "${deny[@]}"
  exit 0
fi

command -v jq >/dev/null 2>&1 || die "jq is required to update $settings; rerun with --no-settings to print the rules"
mkdir -p "$(dirname "$settings")"
[ -f "$settings" ] || echo '{}' >"$settings"
jq empty "$settings" 2>/dev/null || die "$settings is not valid JSON; not modified"

to_json() { printf '%s\n' "$@" | jq -R . | jq -s .; }
tmp=$(mktemp "$settings.XXXXXX")
jq --argjson allow "$(to_json "${allow[@]}")" \
   --argjson ask "$(to_json "${ask[@]}")" \
   --argjson deny "$(to_json "${deny[@]}")" '
  .permissions.allow = (((.permissions.allow // []) + $allow) | unique) |
  .permissions.ask = (((.permissions.ask // []) + $ask) | unique) |
  .permissions.deny = (((.permissions.deny // []) + $deny) | unique)
' "$settings" >"$tmp"
mv "$tmp" "$settings"
echo "added bubble-handoff permission rules to $settings"
