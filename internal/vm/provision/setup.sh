#!/bin/bash
set -eux -o pipefail

# --- jq presence check (idempotent: apt-get install is a no-op if current) ---
# jq is not guaranteed pre-installed on a fresh cloud image; it is required
# below for the CNI loopback patch.
if ! command -v jq >/dev/null 2>&1; then
  apt-get update
  apt-get install -y jq
fi

# --- gVisor install (idempotent: apt-get install is a no-op if current) ---
if ! command -v runsc >/dev/null 2>&1; then
  curl -fsSL https://gvisor.dev/archive.key | gpg --dearmor -o /usr/share/keyrings/gvisor-archive-keyring.gpg
  echo "deb [arch=$(dpkg --print-architecture) signed-by=/usr/share/keyrings/gvisor-archive-keyring.gpg] https://storage.googleapis.com/gvisor/releases release main" \
    > /etc/apt/sources.list.d/gvisor.list
  apt-get update
  apt-get install -y containernetworking-plugins runsc
fi

# --- Force nerdctl to materialize its default "bridge" CNI conflist ---
# /etc/cni/net.d/nerdctl-bridge.conflist does not exist until the default
# network is first used by nerdctl; it is NOT pre-seeded by package install
# alone (Pitfall 1). Never the compose-network path
# (/etc/cni/net.d/default/...) the ai-sandbox prototype used.
nerdctl run --rm alpine:latest true >/dev/null 2>&1

# --- CNI loopback patch (idempotent jq check, corrected path) ---
CONFLIST=/etc/cni/net.d/nerdctl-bridge.conflist
if [ ! -f "$CONFLIST" ]; then
  echo >&2 "bubble: error: expected CNI conflist $CONFLIST was not created by nerdctl bootstrap"
  exit 1
fi
if ! jq -e '[.plugins[].type] | index("loopback")' "$CONFLIST" >/dev/null; then
  cp "$CONFLIST" "$CONFLIST.bak"
  jq '.plugins = ([{"type":"loopback"}] + .plugins)' "$CONFLIST.bak" | tee "$CONFLIST" >/dev/null
fi

# --- VM-native credential directories for bubble shell's auth model ---
# `mkdir -p` is a true no-op on an already-existing directory regardless of
# how many times this line executes — safe under the corrected fact below.
# Note (confirmed via this project's own G-03-21 debug session): this
# entire script actually re-runs on every VM boot, per Lima's
# `provision: mode: system` semantics — not merely once per VM lifetime, as
# earlier phase documentation (03-07-PLAN.md, 03-VERIFICATION.md) claimed.
# Every container bind-mounts these read-write, so `claude login`/`cursor
# login` run inside a `bubble shell` session persists for this VM's
# lifetime, shared across every future container spun from it.
mkdir -p -m 0700 /root/.claude /root/.cursor

# --- VM-native /root/.claude.json identity file (G-03-21) ---
# Claude Code splits its auth/identity state across two locations: the
# `/root/.claude` directory above (holds the OAuth token inside
# `.credentials.json`, already correctly VM-native) and `/root/.claude.json`
# — a FILE, sibling of that directory — holding the `oauthAccount` identity
# object the CLI checks to decide whether it's logged in. This file
# previously had no VM-native persistence path at all, so identity state
# written by `claude login` never survived past the ephemeral container
# that wrote it. Unlike `mkdir -p` above (a true no-op on an existing
# directory), a bare `>` redirect always truncates, so this step is
# explicitly guarded by a `[ ! -f /root/.claude.json ]` existence check to
# stay idempotent — otherwise, since this whole script re-executes on
# every VM boot (see the corrected note above), a VM restart between two
# `bubble shell` sessions would silently wipe out the very identity file
# this fix exists to persist.
if [ ! -f /root/.claude.json ]; then
  printf '{}' > /root/.claude.json
  chmod 0600 /root/.claude.json
fi

mkdir -p /var/lib/bubble
touch /var/lib/bubble/.setup-complete
