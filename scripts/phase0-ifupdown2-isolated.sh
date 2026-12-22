#!/usr/bin/env bash
# Isolated Phase 0 check for Debian/ifupdown2 handling of a /32 address with a
# common gateway. Uses private mount + network namespaces.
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
  exec env PVE_ROUTED_ISOLATED=1 unshare -m -n --propagation private "$0" "$@"
fi

TMP="$(mktemp -d)"
cleanup() {
  set +e
  for ns in vm host; do
    for pid in $(ip netns pids "$ns" 2>/dev/null); do kill "$pid" 2>/dev/null; done
  done
  ip netns del vm 2>/dev/null
  ip netns del host 2>/dev/null
  umount -l /run 2>/dev/null || true
  rm -rf "$TMP"
}
trap cleanup EXIT

mkdir -p "$TMP/run"
mount --bind "$TMP/run" /run

ip netns add vm
ip netns add host
ip link add eth0 type veth peer name peer
ip link set eth0 netns vm
ip link set peer netns host
ip -n vm link set lo up
ip -n vm link set eth0 up
ip -n host link set lo up
ip -n host link set peer up
ip -n host addr add 10.66.100.1/32 dev peer
ip -n host route add 10.66.100.11/32 dev peer

cat > "$TMP/interfaces" <<'EOF'
auto lo
iface lo inet loopback

auto eth0
iface eth0 inet static
    address 10.66.100.11/32
    gateway 10.66.100.1
EOF

ip netns exec vm ifup -L "$TMP/lock" -a -i "$TMP/interfaces"
route="$(ip -n vm -4 route show default)"
echo "guest default route: $route"
grep -q 'onlink' <<<"$route"
ip netns exec vm ping -c 1 -W 1 10.66.100.1 >/dev/null
echo "isolated ifupdown2 check passed"
