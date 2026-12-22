#!/usr/bin/env bash
# Isolated end-to-end Phase 0 check: real pve-routed binary + real FRR +
# fake Proxmox API in a private mount/network namespace.
set -euo pipefail

if [ "${PVE_ROUTED_ISOLATED:-}" != "1" ]; then
  if [ "$(id -u)" -ne 0 ]; then
    echo "run as root (needed for unshare/mount/ip netns setup)" >&2
    exit 1
  fi
  if systemctl is-active --quiet frr 2>/dev/null; then
    echo "host frr.service is active; refusing isolated end-to-end check" >&2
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
  set +e
  [ -n "${SPID:-}" ] && kill "$SPID" 2>/dev/null
  /usr/lib/frr/frrinit.sh stop >/dev/null 2>&1
  ip link del vmbr_bgp >/dev/null 2>&1
  umount -l /etc/frr 2>/dev/null
  umount -l /run 2>/dev/null
  rm -rf "$TMP"
}
trap cleanup EXIT

mkdir -p "$TMP/etc-frr" "$TMP/run"
chown root:frr "$TMP/etc-frr"; chmod 0750 "$TMP/etc-frr"
chown frr:frr "$TMP/run"; chmod 0750 "$TMP/run"
cp /etc/frr/daemons "$TMP/etc-frr/daemons"
sed -i 's/^bfdd=yes/bfdd=no/' "$TMP/etc-frr/daemons"
cp /etc/frr/vtysh.conf "$TMP/etc-frr/vtysh.conf" 2>/dev/null || true
cat > "$TMP/etc-frr/frr.conf" <<'EOF'
frr version 10.6.1
frr defaults datacenter
hostname pve-routed-e2e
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
                cfg = {"net0": vm["net0"], "ipconfig0": vm["ipconfig0"],
                       "tags": vm.get("tags", ""), "digest": vm.get("digest", "d1")}
                if vm.get("lock"):
                    cfg["lock"] = vm["lock"]
                self.send_json(cfg); return
            if kind == "status":
                self.send_json({"vmid": vmid, "status": vm["status"], "qmpstatus": vm["qmpstatus"],
                                "pid": 0, "uptime": vm.get("uptime", 100), "lock": vm.get("lock", "")})
                return
        self.send_json({"error": "not found"}, 404)
http.server.HTTPServer(("127.0.0.1", port), H).serve_forever()
PY

cat > "$TMP/vmstate.json" <<'EOF'
{"vms":[{"vmid":201,"node":"n1","status":"running","qmpstatus":"running","uptime":100,"lock":"",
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
  qemu_source: pidfd
  api_concurrency: 4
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

"$PVE_ROUTED_BIN" -config "$TMP/config.yaml" -state "$TMP/pve-routed-state.json" -once -skip-preflight
route_json="$(vtysh -c 'show ip route 10.66.100.21/32 json')"
bgp_json="$(vtysh -c 'show bgp ipv4 unicast 10.66.100.21/32 json')"
running="$(vtysh -c 'show running-config')"
grep -q '"interfaceName":"vmbr_bgp"' <<<"$route_json"
grep -q '"valid":true' <<<"$bgp_json"
grep -q 'neighbor 10.66.100.21 peer-group PVE-VM' <<<"$running"
grep -q '"outcome": "advertise"' "$TMP/pve-routed-state.json"

cat > "$TMP/vmstate.json" <<'EOF'
{"vms":[{"vmid":201,"node":"n1","status":"stopped","qmpstatus":"stopped","uptime":100,"lock":"",
"net0":"virtio=BC:24:11:AA:CC:01,bridge=vmbr_bgp","ipconfig0":"ip=10.66.100.21/32,gw=10.66.100.1","tags":"bgp-peer","digest":"d1"}]}
EOF
"$PVE_ROUTED_BIN" -config "$TMP/config.yaml" -state "$TMP/pve-routed-state.json" -once -skip-preflight
sleep 1
route_after="$(vtysh -c 'show ip route 10.66.100.21/32 json' | tr -d '[:space:]')"
bgp_after="$(vtysh -c 'show bgp ipv4 unicast 10.66.100.21/32 json' | tr -d '[:space:]')"
running_after="$(vtysh -c 'show running-config')"
[ "$route_after" = "{}" ]
[ "$bgp_after" = "{}" ]
! grep -q 'neighbor 10.66.100.21' <<<"$running_after"
echo "isolated end-to-end check passed"
