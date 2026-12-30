set -eu
bridge=$1 gateway=$2 prefix=$3 id=$4
shift 4

export DEBIAN_FRONTEND=noninteractive
exec 9>/run/bubble-limit-network.lock
flock 9

if ! command -v squid >/dev/null; then
  systemctl mask squid.service
  limits="-o Acquire::http::Timeout=60 -o Acquire::https::Timeout=60 -o Acquire::Retries=3 -o DPkg::Lock::Timeout=300"
  apt-get $limits update -qq
  apt-get $limits install -y -qq --no-install-recommends squid-openssl openssl
fi
id bubble-proxy >/dev/null 2>&1 || useradd --system --no-create-home --shell /usr/sbin/nologin bubble-proxy

nft -f - <<R
table inet bubble_limit_$id
delete table inet bubble_limit_$id
table inet bubble_limit_$id {
  chain from_agent {
    type filter hook prerouting priority -300; policy accept;
    iifname != "$bridge" ip daddr $gateway tcp dport 8888 drop
    iifname != "$bridge" accept
    tcp flags & (fin | syn | rst | ack) == syn limit rate over 50/second burst 1000 packets drop
    ip daddr $gateway tcp dport 8888 accept
    drop
  }
}
table inet bubble_proxy
delete table inet bubble_proxy
table inet bubble_proxy {
  chain from_proxy {
    type filter hook output priority 0; policy accept;
    meta skuid != bubble-proxy accept
    ct state established,related accept
    ip daddr 127.0.0.53 meta l4proto { tcp, udp } th dport 53 accept
    ip daddr { 0.0.0.0/8, 10.0.0.0/8, 100.64.0.0/10, 127.0.0.0/8, 169.254.0.0/16, 172.16.0.0/12, 192.0.0.0/24, 192.168.0.0/16, 198.18.0.0/15, 224.0.0.0/3 } drop
    ip6 daddr { ::/127, ::ffff:0:0/96, 64:ff9b::/96, 64:ff9b:1::/48, 2001::/32, 2002::/16, fc00::/7, fe80::/10, ff00::/8 } drop
    tcp dport { 80, 443 } accept
    drop
  }
}
R

ip link show "$bridge" >/dev/null 2>&1 || ip link add "$bridge" type bridge
ip addr replace "$gateway/$prefix" dev "$bridge"
ip link set "$bridge" up

dir=/etc/bubble/proxy unit=bubble-proxy-$id
mkdir -p "$dir"
if [ ! -s "$dir/unused.pem" ]; then
  (umask 077 && openssl req -x509 -newkey rsa:2048 -nodes -days 36500 -subj /CN=bubble \
    -keyout "$dir/unused.key" -out "$dir/unused.crt" 2>/dev/null &&
    cat "$dir/unused.key" "$dir/unused.crt" > "$dir/unused.new")
  chown bubble-proxy "$dir/unused.new"
  mv "$dir/unused.new" "$dir/unused.pem"
  rm -f "$dir/unused.key" "$dir/unused.crt"
fi
[ $# -gt 0 ] || set -- '^no-site-allowed$'
printf '%s\n' "$@" > "$dir/$id.sites.new"
cat > "$dir/$id.conf.new" <<C
http_port $gateway:8888 ssl-bump tls-cert=$dir/unused.pem generate-host-certificates=off
acl sites dstdom_regex -n -i "$dir/$id.sites"
acl tls_name ssl::server_name_regex -i "$dir/$id.sites"
acl CONNECT method CONNECT
acl http proto HTTP
acl http_port port 80
acl tls_port port 443
acl blocked_tunnel method CONNECT
acl hello at_step SslBump1
http_access deny manager
http_access deny CONNECT !tls_port
http_access deny !CONNECT !http
http_access deny !CONNECT !http_port
http_access deny !sites blocked_tunnel
deny_info TCP_RESET blocked_tunnel
http_access deny !sites
http_access allow all
ssl_bump peek hello
ssl_bump splice tls_name
ssl_bump terminate all
cache deny all
cache_mem 8 MB
max_filedescriptors 4096
client_persistent_connections off
via off
forwarded_for delete
httpd_suppress_version_string on
visible_hostname bubble-proxy
pinger_enable off
shutdown_lifetime 1 second
pid_filename none
coredump_dir none
cache_log /dev/null
logformat bubble bubble-net %ts.%03tu %>a:%>p %Ss %>Hs %ssl::bump_mode %rm %#>rd %>rP %#ssl::>sni %>st %<st %err_code
access_log syslog:daemon.info bubble
C
if ! systemctl is-active --quiet "$unit" ||
  ! cmp -s "$dir/$id.sites.new" "$dir/$id.sites" ||
  ! cmp -s "$dir/$id.conf.new" "$dir/$id.conf"; then
  systemctl stop "$unit" 2>/dev/null || true
  systemctl reset-failed "$unit" 2>/dev/null || true
  mv "$dir/$id.sites.new" "$dir/$id.sites"
  mv "$dir/$id.conf.new" "$dir/$id.conf"
  systemd-run --quiet --unit "$unit" -p User=bubble-proxy -p Restart=on-failure \
    -p ProtectHome=yes -p ProtectSystem=strict -p PrivateTmp=yes -p PrivateDevices=yes \
    -p ProtectKernelTunables=yes -p ProtectKernelModules=yes -p ProtectControlGroups=yes \
    -p NoNewPrivileges=yes -p CapabilityBoundingSet= -p RestrictNamespaces=yes -p LockPersonality=yes \
    -p RestrictAddressFamilies="AF_INET AF_INET6 AF_UNIX AF_NETLINK" -p SystemCallFilter=@system-service \
    -p MemoryMax=512M -p TasksMax=64 -p LogRateLimitIntervalSec=0 \
    /usr/sbin/squid -N -d 1 -f "$dir/$id.conf" 9>&-
fi
rm -f "$dir/$id.sites.new" "$dir/$id.conf.new"

for _ in $(seq 50); do
  [ -z "$(ss -Hltn "src $gateway:8888")" ] || exit 0
  sleep 0.1
done
echo "the proxy did not start:" >&2
journalctl -u "$unit" --no-pager -n 5 -o cat >&2
exit 1
