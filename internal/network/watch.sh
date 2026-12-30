set -eu
id=$1 mac=$2 watch=$3
unit=bubble-watch-$id
group=$((0x$(printf %s "$id" | cut -c1-4)))
[ "$group" -ne 0 ] || group=1

exec 9>/run/bubble-watch-network.lock
flock -w 30 9

dir=/etc/bubble/watch
mkdir -p "$dir"
printf %s "$watch" > "$dir/$id.new"
if ! systemctl is-active --quiet "$unit" || ! cmp -s "$dir/$id.new" "$dir/$id.py"; then
  systemctl stop "$unit" 2>/dev/null || true
  systemctl reset-failed "$unit" 2>/dev/null || true
  mv "$dir/$id.new" "$dir/$id.py"
  systemd-run --quiet --unit "$unit" --service-type=notify -p TimeoutStartSec=20 -p Restart=on-failure -p RestartSec=3 \
    -p SyslogIdentifier="$unit" -p DynamicUser=yes -p NotifyAccess=main \
    -p AmbientCapabilities=CAP_NET_ADMIN -p CapabilityBoundingSet=CAP_NET_ADMIN -p NoNewPrivileges=yes \
    -p ProtectHome=yes -p ProtectSystem=strict -p PrivateDevices=yes -p ProtectKernelTunables=yes \
    -p ProtectKernelModules=yes -p ProtectControlGroups=yes -p RestrictNamespaces=yes -p LockPersonality=yes \
    -p RestrictAddressFamilies="AF_NETLINK AF_UNIX" -p SystemCallFilter=@system-service \
    -p MemoryMax=256M -p TasksMax=8 -p LogRateLimitIntervalSec=0 \
    /usr/bin/python3 -I "$dir/$id.py" "$group" "$(date +%s)" 9>&-
fi
rm -f "$dir/$id.new"

resolvers=$(cat /run/systemd/resolve/resolv.conf /etc/resolv.conf 2>/dev/null |
  awk '$1 == "nameserver" && $2 ~ /^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$/ && !seen[$2]++ { printf "%s%s", sep, $2; sep = ", " }')
own_dns=
[ -z "$resolvers" ] || own_dns="ip daddr { $resolvers } meta l4proto { tcp, udp } th dport 53 return"

nft -f - <<R
table inet bubble_watch_$id {
  set sandboxes { type ether_addr; }
  chain forwarded { type filter hook forward priority -5; policy accept; }
  chain to_vm { type filter hook input priority -5; policy accept; }
  chain seen { }
}
flush chain inet bubble_watch_$id forwarded
flush chain inet bubble_watch_$id to_vm
flush chain inet bubble_watch_$id seen
table inet bubble_watch_$id {
  chain forwarded { ether saddr @sandboxes jump seen; }
  chain to_vm { ether saddr @sandboxes jump seen; }
  chain seen {
    meta nfproto != ipv4 return
    $own_dns
    meta l4proto udp ct original packets <= 3 log group $group snaplen 128 queue-threshold 1
    meta l4proto tcp ct original packets <= 10 log group $group snaplen 4096 queue-threshold 1 return
    tcp flags & (fin | rst) != 0 log group $group snaplen 128 queue-threshold 1
  }
}
add element inet bubble_watch_$id sandboxes { $mac }
R
