#!/bin/bash
set -eux -o pipefail

LOG_FILE=/var/log/bubble/setup.log
mkdir -p "$(dirname "$LOG_FILE")"
exec > >(tee -a "$LOG_FILE") 2>&1

mkdir -p /var/lib/bubble
rm -f /var/lib/bubble/.setup-failed
trap 'rc=$?; [ "$rc" -eq 0 ] || echo "$rc" > /var/lib/bubble/.setup-failed' EXIT

# A stalled download must fail the setup instead of holding it open until
# Lima's 45-minute limit, so every network step has a limit of its own.
APT_LIMITS=(-o Acquire::http::Timeout=60 -o Acquire::https::Timeout=60 -o Acquire::Retries=3)

if ! command -v jq >/dev/null 2>&1; then
  apt-get "${APT_LIMITS[@]}" update
  apt-get "${APT_LIMITS[@]}" install -y jq
fi

if ! command -v runsc >/dev/null 2>&1; then
  curl -fsSL --connect-timeout 30 --max-time 120 --retry 3 https://gvisor.dev/archive.key | gpg --dearmor -o /usr/share/keyrings/gvisor-archive-keyring.gpg
  echo "deb [arch=$(dpkg --print-architecture) signed-by=/usr/share/keyrings/gvisor-archive-keyring.gpg] https://storage.googleapis.com/gvisor/releases release main" \
    > /etc/apt/sources.list.d/gvisor.list
  apt-get "${APT_LIMITS[@]}" update
  apt-get "${APT_LIMITS[@]}" install -y containernetworking-plugins runsc
fi

# Force nerdctl to materialize its default "bridge" CNI conflist ---
# /etc/cni/net.d/nerdctl-bridge.conflist does not exist until the default
# network is first used by nerdctl; it is NOT pre-seeded by package install
# alone (Pitfall 1). Never the compose-network path
# (/etc/cni/net.d/default/...) the ai-sandbox prototype used.
timeout 600 nerdctl run --rm alpine:latest true >/dev/null 2>&1

# CNI loopback patch
CONFLIST=/etc/cni/net.d/nerdctl-bridge.conflist
if [ ! -f "$CONFLIST" ]; then
  echo >&2 "bubble: error: expected CNI conflist $CONFLIST was not created by nerdctl bootstrap"
  exit 1
fi
if ! jq -e '(([.plugins[].type] | map(select(. == "loopback")) | length) == 1) and (.plugins[-1].type == "loopback")' "$CONFLIST" >/dev/null; then
  cp "$CONFLIST" "$CONFLIST.bak"
  jq '.plugins = ((.plugins | map(select(.type != "loopback"))) + [{"type":"loopback"}])' "$CONFLIST.bak" | tee "$CONFLIST" >/dev/null
fi

touch /var/lib/bubble/.setup-complete
