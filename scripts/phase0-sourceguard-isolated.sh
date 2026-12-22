#!/usr/bin/env bash
# Isolated Phase 0 check for nftables source guard: allowed source passes,
# source outside source_accept_ranges is dropped.
set -euo pipefail

if [ "${PVE_ROUTED_ISOLATED:-}" != "1" ]; then
  if [ "$(id -u)" -ne 0 ]; then
    echo "run as root (needed for unshare/mount/netns setup)" >&2
    exit 1
  fi
  if ! unshare -m -n --propagation private true 2>/dev/null; then
    echo "unshare -m -n is not available" >&2
    exit 1
  fi
  exec env PVE_ROUTED_ISOLATED=1 unshare -m -n --propagation private "$0" "$@"
fi

BIN="${PVE_ROUTED_CTL_BIN:-/usr/bin/pve-routedctl}"
if [ ! -x "$BIN" ]; then
  echo "pve-routedctl binary not found or not executable: $BIN" >&2
  exit 1
fi

TMP="$(mktemp -d)"
cleanup() {
  set +e
  ip netns del sender 2>/dev/null
  umount -l /run 2>/dev/null
  rm -rf "$TMP"
}
trap cleanup EXIT

mkdir -p "$TMP/run"
mount --bind "$TMP/run" /run

ip netns add sender
ip link add tap101i0 type veth peer name eth0
ip link set eth0 netns sender
ip link set tap101i0 up
ip addr add 10.66.100.1/32 dev tap101i0
ip route add 10.66.100.11/32 dev tap101i0
ip route add 192.0.2.1/32 dev tap101i0
ip -n sender link set lo up
ip -n sender link set eth0 up
ip -n sender addr add 10.66.100.11/32 dev eth0
ip -n sender route add 10.66.100.1/32 dev eth0 scope link

# Baseline connectivity before applying the guard.
ip netns exec sender ping -c 1 -W 1 10.66.100.1 >/dev/null

cat > "$TMP/config.yaml" <<'EOF'
mode: active
proxmox:
  node: n1
  endpoint: http://127.0.0.1:8006
  token_file: /tmp/token
  ca_file: ""
events: {}
frr:
  asn: 65101
  vtysh: /usr/bin/vtysh
  timeout: 3s
  static_tag: 42000
networks:
  - bridge: vmbr_bgp
    gateway: 10.66.100.1
    fixed_pool: 10.66.100.0/24
    excluded_addresses: [10.66.100.0, 10.66.100.1, 10.66.100.255]
    source_accept_ranges: [10.66.100.0/24, 10.66.101.0/24]
EOF

"$BIN" source-guard -config "$TMP/config.yaml" -bridge vmbr_bgp -tap tap101i0 -apply >/dev/null
nft list table inet pve_routed | grep -q 'tap101i0'

# Allowed source still works.
ip netns exec sender ping -c 1 -W 1 10.66.100.1 >/dev/null

# Source outside the configured ranges must be dropped.
ip -n sender addr add 192.0.2.1/32 dev eth0
if ip netns exec sender ping -c 1 -W 1 -I 192.0.2.1 10.66.100.1 >/dev/null 2>&1; then
  echo "source outside source_accept_ranges was not dropped" >&2
  exit 1
fi

# Explicit cleanup removes the table and restores connectivity.
"$BIN" source-guard -config "$TMP/config.yaml" -cleanup -apply >/dev/null
if nft list table inet pve_routed >/dev/null 2>&1; then
  echo "source guard table still exists after cleanup" >&2
  exit 1
fi
ip netns exec sender ping -c 1 -W 1 -I 192.0.2.1 10.66.100.1 >/dev/null

echo "isolated source guard check passed"
