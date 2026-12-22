#!/usr/bin/env bash
# Isolated Phase 0 check for rtnetlink TAP LinkWatcher.
set -euo pipefail

if [ "${PVE_ROUTED_ISOLATED:-}" != "1" ]; then
  if [ "$(id -u)" -ne 0 ]; then
    echo "run as root (needed for unshare setup)" >&2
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
  ip link del tap101i0 >/dev/null 2>&1
  rm -rf "$TMP"
}
trap cleanup EXIT

ip link set lo up
"$BIN" watch-links -pattern '^tap([0-9]+)i([0-9]+)$' -duration 2s >"$TMP/out" 2>&1 &
WPID=$!
sleep 0.3
ip link add tap101i0 type veth peer name tap101i0p
ip link set tap101i0 up
sleep 0.5
ip link del tap101i0
wait "$WPID" || true

grep -q 'kind=resync' "$TMP/out"
grep -q 'kind=new vmid=101 nic=0 name=tap101i0' "$TMP/out"
grep -q 'kind=delete vmid=101 nic=0 name=tap101i0' "$TMP/out"
echo "isolated LinkWatcher check passed"
