#!/usr/bin/env bash
# Isolated Phase 0 check for host FRR <-> VM FRR eBGP, prefix-list filtering,
# and VIP advertisement. Uses private mount + network namespaces.
set -euo pipefail

if [ "${PVE_ROUTED_ISOLATED:-}" != "1" ]; then
  if [ "$(id -u)" -ne 0 ]; then
    echo "run as root (needed for unshare/mount/ip netns setup)" >&2
    exit 1
  fi
  if systemctl is-active --quiet frr 2>/dev/null; then
    echo "host frr.service is active; refusing isolated eBGP check" >&2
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
  ip netns exec vm /usr/lib/frr/frrinit.sh stop vm201 >/dev/null 2>&1
  /usr/lib/frr/frrinit.sh stop >/dev/null 2>&1
  ip netns del vm 2>/dev/null
  ip link del vmbr_bgp 2>/dev/null
  umount -l /etc/frr 2>/dev/null
  umount -l /run 2>/dev/null
  rm -rf "$TMP"
}
trap cleanup EXIT

mkdir -p "$TMP/etc-frr/vm201" "$TMP/run"
chown root:frr "$TMP/etc-frr" "$TMP/etc-frr/vm201"; chmod 0750 "$TMP/etc-frr" "$TMP/etc-frr/vm201"
chown frr:frr "$TMP/run"; chmod 0750 "$TMP/run"
cp /etc/frr/daemons "$TMP/etc-frr/daemons"
sed -i 's/^bfdd=yes/bfdd=no/' "$TMP/etc-frr/daemons"
cp /etc/frr/vtysh.conf "$TMP/etc-frr/vtysh.conf" 2>/dev/null || true

cat > "$TMP/etc-frr/frr.conf" <<'EOF'
frr version 10.6.1
frr defaults datacenter
hostname pve-routed-host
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
cp "$TMP/etc-frr/daemons" "$TMP/etc-frr/vm201/daemons"
sed -i 's/^bfdd=yes/bfdd=no/' "$TMP/etc-frr/vm201/daemons"
cp /etc/frr/vtysh.conf "$TMP/etc-frr/vm201/vtysh.conf" 2>/dev/null || true
cat > "$TMP/etc-frr/vm201/frr.conf" <<'EOF'
frr version 10.6.1
frr defaults datacenter
hostname vm201
log syslog informational
service integrated-vtysh-config
!
router bgp 65300
 bgp router-id 10.66.100.21
 neighbor 10.66.100.1 remote-as 65200
 neighbor 10.66.100.1 update-source 10.66.100.21
 neighbor 10.66.100.1 disable-connected-check
 address-family ipv4 unicast
  neighbor 10.66.100.1 activate
  network 10.66.101.200/32
 exit-address-family
!
line vty
!
EOF
chown root:frr "$TMP/etc-frr/frr.conf" "$TMP/etc-frr/daemons" "$TMP/etc-frr/vm201/frr.conf" "$TMP/etc-frr/vm201/daemons"
chmod 0640 "$TMP/etc-frr/frr.conf" "$TMP/etc-frr/daemons" "$TMP/etc-frr/vm201/frr.conf" "$TMP/etc-frr/vm201/daemons"
for f in "$TMP/etc-frr/vtysh.conf" "$TMP/etc-frr/vm201/vtysh.conf"; do
  if [ -f "$f" ]; then
    chown root:frrvty "$f" 2>/dev/null || chown root:frr "$f"
    chmod 0640 "$f"
  fi
done
mount --bind "$TMP/etc-frr" /etc/frr
mount --bind "$TMP/run" /run

ip link set lo up
ip link add vmbr_bgp type bridge
ip link set vmbr_bgp up
ip addr add 10.66.100.1/32 dev vmbr_bgp
ip addr add 10.66.12.38/32 dev lo

ip netns add vm
ip link add tap201i0 type veth peer name eth0
ip link set eth0 netns vm
ip link set tap201i0 up
ip link set tap201i0 master vmbr_bgp
ip -n vm link set lo up
ip -n vm link set eth0 up
ip -n vm addr add 10.66.100.21/32 dev eth0
ip -n vm route add 10.66.100.1/32 dev eth0 scope link
ip -n vm route add default via 10.66.100.1 dev eth0
ip -n vm addr add 10.66.101.200/32 dev lo

/usr/lib/frr/frrinit.sh start
ip netns exec vm /usr/lib/frr/frrinit.sh start vm201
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

for i in $(seq 1 20); do
  if vtysh -c 'show bgp ipv4 unicast summary json' | grep -q '"state":"Established"'; then
    break
  fi
  sleep 0.5
done
vtysh -c 'show bgp ipv4 unicast summary json' | grep -q '"state":"Established"'

# Unauthorized prefix must not be accepted.
bad="$(vtysh -c 'show bgp ipv4 unicast 10.66.101.200/32 json' | tr -d '[:space:]')"
[ "$bad" = "{}" ]
bad_route="$(vtysh -c 'show ip route 10.66.101.200/32 json' | tr -d '[:space:]')"
[ "$bad_route" = "{}" ]

# Switch the VM to advertise the authorized VIP.
ip -n vm addr add 10.66.101.100/32 dev lo
ip netns exec vm vtysh -N vm201 \
  -c 'configure terminal' \
  -c 'router bgp 65300' \
  -c 'address-family ipv4 unicast' \
  -c 'no network 10.66.101.200/32' \
  -c 'network 10.66.101.100/32' \
  -c 'exit-address-family' \
  -c 'exit'

for i in $(seq 1 20); do
  if vtysh -c 'show bgp ipv4 unicast 10.66.101.100/32 json' | grep -q '"valid":true'; then
    break
  fi
  sleep 0.5
done
vip_bgp="$(vtysh -c 'show bgp ipv4 unicast 10.66.101.100/32 json')"
grep -q '"valid":true' <<<"$vip_bgp"
grep -q '65300' <<<"$vip_bgp"
vip_route="$(vtysh -c 'show ip route 10.66.101.100/32 json')"
grep -q '10.66.100.21' <<<"$vip_route"
grep -q 'vmbr_bgp' <<<"$vip_route"
echo "isolated eBGP/VIP check passed"
