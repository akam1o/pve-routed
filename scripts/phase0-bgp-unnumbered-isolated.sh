#!/usr/bin/env bash
# Isolated Phase 0 check for BGP unnumbered host <-> Leaf connectivity over
# IPv6 link-local interfaces with IPv4 /32 route exchange.
set -euo pipefail

if [ "${PVE_ROUTED_ISOLATED:-}" != "1" ]; then
  if [ "$(id -u)" -ne 0 ]; then
    echo "run as root (needed for unshare/mount/netns setup)" >&2
    exit 1
  fi
  if systemctl is-active --quiet frr 2>/dev/null; then
    echo "host frr.service is active; refusing isolated BGP unnumbered check" >&2
    exit 1
  fi
  if ! unshare -m -n --propagation private true 2>/dev/null; then
    echo "unshare -m -n is not available" >&2
    exit 1
  fi
  exec env PVE_ROUTED_ISOLATED=1 unshare -m -n --propagation private "$0" "$@"
fi

TMP="$(mktemp -d)"
cleanup() {
  set +e
  ip netns exec leaf /usr/lib/frr/frrinit.sh stop leaf >/dev/null 2>&1
  /usr/lib/frr/frrinit.sh stop >/dev/null 2>&1
  ip netns del leaf 2>/dev/null
  umount -l /etc/frr 2>/dev/null
  umount -l /run 2>/dev/null
  rm -rf "$TMP"
}
trap cleanup EXIT

mkdir -p "$TMP/etc-frr/leaf" "$TMP/run"
chown root:frr "$TMP/etc-frr" "$TMP/etc-frr/leaf"; chmod 0750 "$TMP/etc-frr" "$TMP/etc-frr/leaf"
chown frr:frr "$TMP/run"; chmod 0750 "$TMP/run"
cp /etc/frr/daemons "$TMP/etc-frr/daemons"
sed -i 's/^bfdd=yes/bfdd=no/' "$TMP/etc-frr/daemons"
cp "$TMP/etc-frr/daemons" "$TMP/etc-frr/leaf/daemons"
sed -i 's/^bfdd=yes/bfdd=no/' "$TMP/etc-frr/leaf/daemons"
cp /etc/frr/vtysh.conf "$TMP/etc-frr/vtysh.conf" 2>/dev/null || true
cp /etc/frr/vtysh.conf "$TMP/etc-frr/leaf/vtysh.conf" 2>/dev/null || true

cat > "$TMP/etc-frr/frr.conf" <<'EOF'
frr version 10.6.1
frr defaults datacenter
hostname pve-routed-host
log syslog informational
service integrated-vtysh-config
!
router bgp 65101
 bgp router-id 10.66.12.38
 bgp network import-check
 neighbor host0 interface remote-as external
 address-family ipv4 unicast
  network 10.66.100.21/32
  neighbor host0 activate
 exit-address-family
!
line vty
!
EOF
cat > "$TMP/etc-frr/leaf/frr.conf" <<'EOF'
frr version 10.6.1
frr defaults datacenter
hostname pve-routed-leaf
log syslog informational
service integrated-vtysh-config
!
router bgp 65200
 bgp router-id 10.66.12.39
 bgp network import-check
 neighbor leaf0 interface remote-as external
 address-family ipv4 unicast
  network 10.66.101.100/32
  neighbor leaf0 activate
 exit-address-family
!
line vty
!
EOF
chown root:frr "$TMP/etc-frr/frr.conf" "$TMP/etc-frr/daemons" "$TMP/etc-frr/leaf/frr.conf" "$TMP/etc-frr/leaf/daemons"
chmod 0640 "$TMP/etc-frr/frr.conf" "$TMP/etc-frr/daemons" "$TMP/etc-frr/leaf/frr.conf" "$TMP/etc-frr/leaf/daemons"
for f in "$TMP/etc-frr/vtysh.conf" "$TMP/etc-frr/leaf/vtysh.conf"; do
  if [ -f "$f" ]; then
    chown root:frrvty "$f" 2>/dev/null || chown root:frr "$f"
    chmod 0640 "$f"
  fi
done
mount --bind "$TMP/etc-frr" /etc/frr
mount --bind "$TMP/run" /run

ip link set lo up
ip addr add 10.66.12.38/32 dev lo
ip addr add 10.66.100.21/32 dev lo
ip link add host0 type veth peer name leaf0
ip link set host0 up
ip netns add leaf
ip link set leaf0 netns leaf
ip -n leaf link set lo up
ip -n leaf link set leaf0 up
ip -n leaf addr add 10.66.12.39/32 dev lo
ip -n leaf addr add 10.66.101.100/32 dev lo
sleep 1

/usr/lib/frr/frrinit.sh start
ip netns exec leaf /usr/lib/frr/frrinit.sh start leaf
sleep 3

for i in $(seq 1 20); do
  if vtysh -c 'show bgp ipv4 unicast summary json' | grep -q '"state":"Established"'; then
    break
  fi
  sleep 0.5
done
vtysh -c 'show bgp ipv4 unicast summary json' | grep -q '"state":"Established"'

host_vip="$(vtysh -c 'show bgp ipv4 unicast 10.66.101.100/32 json')"
grep -q '"valid":true' <<<"$host_vip"

leaf_route="$(ip netns exec leaf vtysh -N leaf -c 'show bgp ipv4 unicast 10.66.100.21/32 json')"
grep -q '"valid":true' <<<"$leaf_route"

echo "isolated BGP unnumbered check passed"
