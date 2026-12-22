#!/usr/bin/env bash
# Isolated Phase 0 FRR check. Runs FRR in a private mount + network namespace
# so the host /etc/frr, /run/frr, and network are not modified.
set -euo pipefail

if [ "${PVE_ROUTED_ISOLATED:-}" != "1" ]; then
  if [ "$(id -u)" -ne 0 ]; then
    echo "run as root (needed for unshare/mount/ip netns setup)" >&2
    exit 1
  fi
  if systemctl is-active --quiet frr 2>/dev/null; then
    echo "host frr.service is active; refusing isolated FRR check" >&2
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
  /usr/lib/frr/frrinit.sh stop >/dev/null 2>&1
  ip link del vmbr_bgp >/dev/null 2>&1
  rm -rf "$TMP"
}
trap cleanup EXIT

mkdir -p "$TMP/etc" "$TMP/run"
chown root:frr "$TMP/etc"; chmod 0750 "$TMP/etc"
chown frr:frr "$TMP/run"; chmod 0750 "$TMP/run"
cp /etc/frr/daemons "$TMP/etc/daemons"
sed -i 's/^bfdd=yes/bfdd=no/' "$TMP/etc/daemons"
cp /etc/frr/vtysh.conf "$TMP/etc/vtysh.conf" 2>/dev/null || true
cat > "$TMP/etc/frr.conf" <<'EOF'
frr version 10.6.1
frr defaults datacenter
hostname pve-routed-test
log syslog informational
service integrated-vtysh-config
!
route-map RM-VM-DENY deny 10
!
router bgp 65101
 bgp router-id 10.66.12.38
 bgp network import-check
 neighbor PVE-VM peer-group
 neighbor PVE-VM remote-as 65300
 neighbor PVE-VM local-as 65200 no-prepend replace-as
 neighbor PVE-VM update-source 10.66.100.1
 neighbor PVE-VM disable-connected-check
 address-family ipv4 unicast
  network 10.66.12.38/32
  neighbor PVE-VM activate
  neighbor PVE-VM route-map RM-VM-DENY in
  neighbor PVE-VM route-map RM-VM-DENY out
 exit-address-family
!
line vty
!
EOF
chown root:frr "$TMP/etc/frr.conf" "$TMP/etc/daemons"
chmod 0640 "$TMP/etc/frr.conf" "$TMP/etc/daemons"
if [ -f "$TMP/etc/vtysh.conf" ]; then
  chown root:frrvty "$TMP/etc/vtysh.conf" 2>/dev/null || chown root:frr "$TMP/etc/vtysh.conf"
  chmod 0640 "$TMP/etc/vtysh.conf"
fi

mount --bind "$TMP/etc" /etc/frr
mount --bind "$TMP/run" /run/frr

ip link set lo up
ip link add vmbr_bgp type bridge
ip link set vmbr_bgp up
ip addr add 10.66.100.1/32 dev vmbr_bgp
ip addr add 10.66.12.38/32 dev lo

/usr/lib/frr/frrinit.sh start
sleep 2

vtysh \
  -c 'configure terminal' \
  -c 'ip route 10.66.100.21/32 vmbr_bgp tag 42000' \
  -c 'ip prefix-list PVER-201-0 seq 10 permit 10.66.101.100/32' \
  -c 'route-map PVER-201-0 permit 10' \
  -c 'match ip address prefix-list PVER-201-0' \
  -c 'exit' \
  -c 'router bgp 65101' \
  -c 'neighbor 10.66.100.21 peer-group PVE-VM' \
  -c 'neighbor 10.66.100.21 description pve-routed-vm201-net0' \
  -c 'address-family ipv4 unicast' \
  -c 'network 10.66.100.21/32' \
  -c 'neighbor 10.66.100.21 route-map PVER-201-0 in' \
  -c 'neighbor 10.66.100.21 maximum-prefix 1' \
  -c 'exit-address-family' \
  -c 'exit'

sleep 1
route_json="$(vtysh -c 'show ip route 10.66.100.21/32 json')"
bgp_json="$(vtysh -c 'show bgp ipv4 unicast 10.66.100.21/32 json')"
grep -q '"interfaceName":"vmbr_bgp"' <<<"$route_json"
grep -q '"fib":true' <<<"$route_json"
grep -q '"valid":true' <<<"$bgp_json"

vtysh \
  -c 'configure terminal' \
  -c 'router bgp 65101' \
  -c 'no neighbor 10.66.100.21' \
  -c 'address-family ipv4 unicast' \
  -c 'no network 10.66.100.21/32' \
  -c 'exit-address-family' \
  -c 'exit' \
  -c 'no route-map PVER-201-0' \
  -c 'no ip prefix-list PVER-201-0' \
  -c 'no ip route 10.66.100.21/32 vmbr_bgp tag 42000'

sleep 2
route_after="$(vtysh -c 'show ip route 10.66.100.21/32 json' | tr -d '[:space:]')"
bgp_after="$(vtysh -c 'show bgp ipv4 unicast 10.66.100.21/32 json' | tr -d '[:space:]')"
[ "$route_after" = "{}" ]
[ "$bgp_after" = "{}" ]

echo "isolated FRR check passed"
