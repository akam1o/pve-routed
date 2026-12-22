#!/usr/bin/env bash
# Isolated Phase 0 check for the resident pve-routed daemon event loop:
# LinkWatcher TAP create/delete -> debounce -> reconcile -> FRR apply/withdraw.
set -euo pipefail

if [ "${PVE_ROUTED_ISOLATED:-}" != "1" ]; then
  if [ "$(id -u)" -ne 0 ]; then
    echo "run as root (needed for unshare/mount setup)" >&2
    exit 1
  fi
  if systemctl is-active --quiet frr 2>/dev/null; then
    echo "host frr.service is active; refusing isolated daemon check" >&2
    exit 1
  fi
  if ! unshare -m -n --propagation private true 2>/dev/null; then
    echo "unshare -m -n is not available" >&2
    exit 1
  fi
  exec env PVE_ROUTED_ISOLATED=1 unshare -m -n --propagation private "$0" "$@"
fi

PVE_ROUTED_BIN="${PVE_ROUTED_BIN:-/usr/bin/pve-routed}"
if [ ! -x "$PVE_ROUTED_BIN" ]; then
  echo "pve-routed binary not found or not executable: $PVE_ROUTED_BIN" >&2
  exit 1
fi

TMP="$(mktemp -d)"
cleanup() {
  rc=$?
  set +e
  if [ "$rc" -ne 0 ] && [ -f "$TMP/daemon.log" ]; then
    echo "=== daemon.log ===" >&2
    cat "$TMP/daemon.log" >&2
  fi
  [ -n "${DPID:-}" ] && kill "$DPID" 2>/dev/null
  [ -n "${SPID:-}" ] && kill "$SPID" 2>/dev/null
  [ -n "${SLEEP_PID:-}" ] && kill "$SLEEP_PID" 2>/dev/null
  ip link del tap201i0 >/dev/null 2>&1
  /usr/lib/frr/frrinit.sh stop >/dev/null 2>&1
  ip link del vmbr_bgp >/dev/null 2>&1
  umount -l /etc/frr 2>/dev/null
  umount -l /run 2>/dev/null
  rm -rf "$TMP"
}
trap cleanup EXIT

mkdir -p "$TMP" 2>/dev/null || true
mkdir -p "$TMP/etc-frr" "$TMP/run"
chown root:frr "$TMP/etc-frr"; chmod 0750 "$TMP/etc-frr"
chown frr:frr "$TMP/run"; chmod 0750 "$TMP/run"
cp /etc/frr/daemons "$TMP/etc-frr/daemons"
sed -i 's/^bfdd=yes/bfdd=no/' "$TMP/etc-frr/daemons"
cp /etc/frr/vtysh.conf "$TMP/etc-frr/vtysh.conf" 2>/dev/null || true
cat > "$TMP/etc-frr/frr.conf" <<'EOF'
frr version 10.6.1
frr defaults datacenter
hostname pve-routed-daemon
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
chown root:frr "$TMP/etc-frr/frr.conf" "$TMP/etc-frr/daemons"
chmod 0640 "$TMP/etc-frr/frr.conf" "$TMP/etc-frr/daemons"
if [ -f "$TMP/etc-frr/vtysh.conf" ]; then
  chown root:frrvty "$TMP/etc-frr/vtysh.conf" 2>/dev/null || chown root:frr "$TMP/etc-frr/vtysh.conf"
  chmod 0640 "$TMP/etc-frr/vtysh.conf"
fi
mount --bind "$TMP/etc-frr" /etc/frr
mount --bind "$TMP/run" /run

ip link set lo up
ip link add vmbr_bgp type bridge
ip link set vmbr_bgp up
ip addr add 10.66.100.1/32 dev vmbr_bgp
ip addr add 10.66.12.38/32 dev lo
/usr/lib/frr/frrinit.sh start
sleep 2

cat > "$TMP/server.py" <<'PY'
import http.server, json, sys, urllib.parse
state_path, port = sys.argv[1], int(sys.argv[2])
class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass
    def send_json(self, obj, code=200):
        b = json.dumps(obj).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(b)))
        self.end_headers()
        self.wfile.write(b)
    def do_GET(self):
        with open(state_path) as f:
            st = json.load(f)
        path = urllib.parse.urlparse(self.path).path
        if path.startswith("/api2/json"):
            path = path[len("/api2/json"):]
        if path == "/cluster/resources":
            self.send_json([
                {"id": "qemu/%d" % v["vmid"], "type": "qemu", "vmid": v["vmid"],
                 "node": v["node"], "status": v["status"]}
                for v in st["vms"]
            ])
            return
        if path.startswith("/nodes/"):
            parts = path.strip("/").split("/")
            if len(parts) < 5 or parts[2] != "qemu":
                self.send_json({"error": "not found"}, 404); return
            node, vmid, kind = parts[1], int(parts[3]), parts[4]
            vm = next((v for v in st["vms"] if v["vmid"] == vmid and v["node"] == node), None)
            if vm is None:
                self.send_json({"error": "not found"}, 404); return
            if kind == "config":
                self.send_json({"net0": vm["net0"], "ipconfig0": vm["ipconfig0"],
                                "tags": vm.get("tags", ""), "digest": vm.get("digest", "d1")})
                return
            if kind == "status":
                self.send_json({"vmid": vmid, "status": vm["status"], "qmpstatus": vm["qmpstatus"],
                                "pid": vm.get("pid", 0), "uptime": 100, "lock": ""})
                return
        self.send_json({"error": "not found"}, 404)
http.server.HTTPServer(("127.0.0.1", port), H).serve_forever()
PY

cat > "$TMP/vmstate.json" <<'EOF'
{"vms":[{"vmid":201,"node":"n1","status":"stopped","qmpstatus":"stopped",
"net0":"virtio=BC:24:11:AA:CC:01,bridge=vmbr_bgp","ipconfig0":"ip=10.66.100.21/32,gw=10.66.100.1","tags":"bgp-peer","digest":"d1"}]}
EOF
python3 "$TMP/server.py" "$TMP/vmstate.json" 18006 >"$TMP/server.log" 2>&1 &
SPID=$!
sleep 0.5

echo 'root@pam!pve-routed=secret' > "$TMP/token"
cat > "$TMP/config.yaml" <<'EOF'
mode: active
proxmox:
  node: n1
  endpoint: http://127.0.0.1:18006
  token_file: TOKEN_PATH
  ca_file: ""
events:
  tap_pattern: '^tap([0-9]+)i([0-9]+)$'
  qemu_source: pidfd
  debounce: 20ms
  queue_capacity: 64
  api_concurrency: 4
reconcile:
  inventory_interval: 1h
  full_interval: 1h
  config_cache_ttl: 10s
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
    bgp:
      tag: bgp-peer
      peer_group: PVE-VM
      local_as: 65200
      remote_as: 65300
      vip_pool: 10.66.101.0/24
bgp_peers:
  - vmid: 201
    nic: net0
    allowed_prefixes: [10.66.101.100/32]
    maximum_prefix: 1
EOF
sed -i "s#TOKEN_PATH#$TMP/token#" "$TMP/config.yaml"

"$PVE_ROUTED_BIN" -config "$TMP/config.yaml" -state "$TMP/state.json" -skip-preflight >"$TMP/daemon.log" 2>&1 &
DPID=$!
sleep 2

route0="$(vtysh -c 'show ip route 10.66.100.21/32 json' | tr -d '[:space:]')"
[ "$route0" = "{}" ]

# Simulate VM start: update API and create TAP. inventory_interval is 1h, so
# convergence must come from the LinkWatcher event path.
cat > "$TMP/vmstate.json" <<'EOF'
{"vms":[{"vmid":201,"node":"n1","status":"running","qmpstatus":"running",
"net0":"virtio=BC:24:11:AA:CC:01,bridge=vmbr_bgp","ipconfig0":"ip=10.66.100.21/32,gw=10.66.100.1","tags":"bgp-peer","digest":"d1"}]}
EOF
ip link add tap201i0 type veth peer name tap201i0p
ip link set tap201i0 up
ip link set tap201i0p up
for i in $(seq 1 20); do
  if vtysh -c 'show ip route 10.66.100.21/32 json' | grep -q '"interfaceName":"vmbr_bgp"'; then
    break
  fi
  sleep 0.25
done
vtysh -c 'show ip route 10.66.100.21/32 json' | grep -q '"interfaceName":"vmbr_bgp"'

# SIGHUP reload: invalid config is rejected, valid config is accepted.
cp "$TMP/config.yaml" "$TMP/config.good"
echo "unknown_key: true" >> "$TMP/config.yaml"
kill -HUP "$DPID"
sleep 0.5
grep -q '"config reload failed' "$TMP/daemon.log"
vtysh -c 'show ip route 10.66.100.21/32 json' | grep -q '"interfaceName":"vmbr_bgp"'
cp "$TMP/config.good" "$TMP/config.yaml"
kill -HUP "$DPID"
sleep 0.5
grep -q '"config reloaded"' "$TMP/daemon.log"

# Simulate VM stop: update API and delete TAP.
cat > "$TMP/vmstate.json" <<'EOF'
{"vms":[{"vmid":201,"node":"n1","status":"stopped","qmpstatus":"stopped",
"net0":"virtio=BC:24:11:AA:CC:01,bridge=vmbr_bgp","ipconfig0":"ip=10.66.100.21/32,gw=10.66.100.1","tags":"bgp-peer","digest":"d1"}]}
EOF
ip link del tap201i0
for i in $(seq 1 20); do
  if [ "$(vtysh -c 'show ip route 10.66.100.21/32 json' | tr -d '[:space:]')" = "{}" ]; then
    break
  fi
  sleep 0.25
done
route_after="$(vtysh -c 'show ip route 10.66.100.21/32 json' | tr -d '[:space:]')"
[ "$route_after" = "{}" ]

# pidfd path: start a process as the VM PID, advertise, then stop the API
# state without touching the TAP and kill the process. Convergence must come
# from the process-exit event.
sleep 60 &
SLEEP_PID=$!
cat > "$TMP/vmstate.json" <<EOF
{"vms":[{"vmid":201,"node":"n1","status":"running","qmpstatus":"running","pid":$SLEEP_PID,
"net0":"virtio=BC:24:11:AA:CC:01,bridge=vmbr_bgp","ipconfig0":"ip=10.66.100.21/32,gw=10.66.100.1","tags":"bgp-peer","digest":"d1"}]}
EOF
ip link add tap201i0 type veth peer name tap201i0p
ip link set tap201i0 up
ip link set tap201i0p up
for i in $(seq 1 20); do
  if vtysh -c 'show ip route 10.66.100.21/32 json' | grep -q '"interfaceName":"vmbr_bgp"'; then
    break
  fi
  sleep 0.25
done
vtysh -c 'show ip route 10.66.100.21/32 json' | grep -q '"interfaceName":"vmbr_bgp"'
sleep 0.5
cat > "$TMP/vmstate.json" <<EOF
{"vms":[{"vmid":201,"node":"n1","status":"stopped","qmpstatus":"stopped","pid":$SLEEP_PID,
"net0":"virtio=BC:24:11:AA:CC:01,bridge=vmbr_bgp","ipconfig0":"ip=10.66.100.21/32,gw=10.66.100.1","tags":"bgp-peer","digest":"d1"}]}
EOF
kill "$SLEEP_PID" 2>/dev/null || true
wait "$SLEEP_PID" 2>/dev/null || true
for i in $(seq 1 20); do
  if [ "$(vtysh -c 'show ip route 10.66.100.21/32 json' | tr -d '[:space:]')" = "{}" ]; then
    break
  fi
  sleep 0.25
done
route_pidfd="$(vtysh -c 'show ip route 10.66.100.21/32 json' | tr -d '[:space:]')"
[ "$route_pidfd" = "{}" ]

grep -q '"outcome":"advertise"' "$TMP/daemon.log"
grep -q '"outcome":"withdraw"' "$TMP/daemon.log"
kill "$DPID" 2>/dev/null || true
wait "$DPID" 2>/dev/null || true
echo "isolated resident daemon check passed"
