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
# Created once, root-owned, mode 0700 — never synced from the host. Every
# container bind-mounts these read-write, so `claude login`/`cursor login`
# run inside a `bubble shell` session persists for this VM's lifetime,
# shared across every future container spun from it.
mkdir -p -m 0700 /root/.claude /root/.cursor

mkdir -p /var/lib/bubble
touch /var/lib/bubble/.setup-complete
