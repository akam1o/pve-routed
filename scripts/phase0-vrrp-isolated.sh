#!/usr/bin/env bash
# Isolated Phase 0 Keepalived unicast VRRP check over an L3-only topology.
# Uses private mount + network namespaces and removes temporary files and
# netns state on exit. Requires apt package download and root.
set -euo pipefail

if [ "${PVE_ROUTED_ISOLATED:-}" != "1" ]; then
  if [ "$(id -u)" -ne 0 ]; then
    echo "run as root (needed for unshare/netns setup)" >&2
    exit 1
  fi
  if ! unshare -m -n --propagation private true 2>/dev/null; then
    echo "unshare -m -n is not available" >&2
    exit 1
  fi
  TMP_OUT="$(mktemp -d)"
  (cd "$TMP_OUT" && apt-get download keepalived libnl-genl-3-200 >/dev/null 2>&1)
  exec env PVE_ROUTED_ISOLATED=1 WORKDIR="$TMP_OUT" unshare -m -n --propagation private "$0" "$@"
fi

TMP="${WORKDIR:?}"
CREATED_ETC=0
CREATED_OPTS=0
cleanup() {
  set +e
  for ns in vm1 vm2 host1 host2; do
    for pid in $(ip netns pids "$ns" 2>/dev/null); do kill "$pid" 2>/dev/null; done
  done
  for ns in vm1 vm2 host1 host2; do ip netns del "$ns" 2>/dev/null; done
  if [ "$CREATED_ETC" = "1" ]; then
    rm -rf /etc/keepalived
  elif [ "$CREATED_OPTS" = "1" ]; then
    rm -f /etc/keepalived/keepalived.config-opts
  fi
  umount -R /run 2>/dev/null || true
  umount -l /run 2>/dev/null || true
  rm -rf "$TMP"
}
trap cleanup EXIT

mkdir -p "$TMP/run"
mount --bind "$TMP/run" /run
cd "$TMP"
mkdir k l
dpkg-deb -x keepalived_*.deb k
dpkg-deb -x libnl-genl-3-200_*.deb l
if [ ! -e /etc/keepalived ]; then
  mkdir -p /etc/keepalived
  CREATED_ETC=1
fi
if [ ! -e /etc/keepalived/keepalived.config-opts ]; then
  cp k/etc/keepalived/keepalived.config-opts /etc/keepalived/
  CREATED_OPTS=1
fi
KEEPALIVED="$TMP/k/usr/sbin/keepalived"
LIBPATH="$TMP/l/usr/lib/x86_64-linux-gnu"

for ns in vm1 vm2 host1 host2; do ip netns add "$ns"; done

ip link add v1 type veth peer name h1
ip link set v1 netns vm1
ip link set h1 netns host1
ip link add f1 type veth peer name f2
ip link set f1 netns host1
ip link set f2 netns host2
ip link add h2 type veth peer name v2
ip link set h2 netns host2
ip link set v2 netns vm2

ip -n vm1 link set lo up
ip -n vm1 link set v1 up
ip -n vm1 addr add 10.66.100.21/32 dev v1
ip -n vm1 route add 10.66.100.1/32 dev v1 scope link
ip -n vm1 route add default via 10.66.100.1 dev v1

ip -n vm2 link set lo up
ip -n vm2 link set v2 up
ip -n vm2 addr add 10.66.100.22/32 dev v2
ip -n vm2 route add 10.66.100.1/32 dev v2 scope link
ip -n vm2 route add default via 10.66.100.1 dev v2

ip -n host1 link set lo up
ip -n host1 link set h1 up
ip -n host1 link set f1 up
ip -n host1 addr add 10.66.100.1/32 dev h1
ip -n host1 addr add 172.16.0.1/30 dev f1
ip netns exec host1 sysctl -qw net.ipv4.ip_forward=1
ip -n host1 route add 10.66.100.21/32 dev h1
ip -n host1 route add 10.66.100.22/32 via 172.16.0.2 dev f1

ip -n host2 link set lo up
ip -n host2 link set h2 up
ip -n host2 link set f2 up
ip -n host2 addr add 10.66.100.1/32 dev h2
ip -n host2 addr add 172.16.0.2/30 dev f2
ip netns exec host2 sysctl -qw net.ipv4.ip_forward=1
ip -n host2 route add 10.66.100.22/32 dev h2
ip -n host2 route add 10.66.100.21/32 via 172.16.0.1 dev f2

ip netns exec vm1 ping -c 1 -W 1 10.66.100.22 >/dev/null

cat > "$TMP/ka1.conf" <<'EOF'
global_defs {
    router_id VM201
}
vrrp_instance VI_1 {
    state MASTER
    interface v1
    virtual_router_id 51
    priority 150
    advert_int 1
    unicast_src_ip 10.66.100.21
    unicast_peer { 10.66.100.22 }
    virtual_ipaddress { 10.66.101.100/32 dev v1 }
}
EOF
cat > "$TMP/ka2.conf" <<'EOF'
global_defs {
    router_id VM202
}
vrrp_instance VI_1 {
    state BACKUP
    interface v2
    virtual_router_id 51
    priority 100
    advert_int 1
    unicast_src_ip 10.66.100.22
    unicast_peer { 10.66.100.21 }
    virtual_ipaddress { 10.66.101.100/32 dev v2 }
}
EOF

mkdir -p "$TMP/run1" "$TMP/run2"
ip netns exec vm1 unshare -m --propagation private bash -c "mount --bind '$TMP/run1' /run; exec env LD_LIBRARY_PATH='$LIBPATH' '$KEEPALIVED' -n -l -f '$TMP/ka1.conf' -p '$TMP/ka1.pid'" >"$TMP/ka1.log" 2>&1 &
KP1=$!
ip netns exec vm2 unshare -m --propagation private bash -c "mount --bind '$TMP/run2' /run; exec env LD_LIBRARY_PATH='$LIBPATH' '$KEEPALIVED' -n -l -f '$TMP/ka2.conf' -p '$TMP/ka2.pid'" >"$TMP/ka2.log" 2>&1 &
KP2=$!
sleep 4

vip1="$(ip -n vm1 -4 addr show dev v1 | grep -c '10.66.101.100' || true)"
vip2="$(ip -n vm2 -4 addr show dev v2 | grep -c '10.66.101.100' || true)"
echo "initial vip vm1=$vip1 vm2=$vip2"
[ "$vip1" -eq 1 ]
[ "$vip2" -eq 0 ]

kill "$KP1" 2>/dev/null || true
wait "$KP1" 2>/dev/null || true
sleep 5
vip1="$(ip -n vm1 -4 addr show dev v1 | grep -c '10.66.101.100' || true)"
vip2="$(ip -n vm2 -4 addr show dev v2 | grep -c '10.66.101.100' || true)"
echo "after failover vip vm1=$vip1 vm2=$vip2"
[ "$vip1" -eq 0 ]
[ "$vip2" -eq 1 ]
echo "isolated VRRP check passed"
