# pve-routed Implementation Specification

The target is QEMU VMs running on Proxmox VE in GC2. Implement a per-node systemd service and management CLI in Go. The project name is provisional. The examples below assume pve01's representative IP 10.66.12.38/32 and the existing inband setup. VM addresses, ASNs, MACs, tags, and timers are examples for verification and must be configurable per environment.

## 1. Goals and Constraints

Ordinary VM users select the target bridge in Proxmox Network and enter a fixed IPv4 /32 and the common gateway in Cloud-Init IP Config. The node where the VM starts advertises the fixed IP and withdraws it on stop. Live migration and HA restart must keep the same IP and gateway.

- **Do not use hookscripts.** Do not register scripts on VMs, add boot callbacks, notification sockets, or guest-agent dependencies. Normal start, stop, and migration are re-evaluated immediately from rtnetlink and per-VM QEMU monitoring. Periodic sync repairs missed events and configuration drift.
- **Use FRR staticd interface-scoped static routes together with explicit bgpd `network` statements.** Do not add redistribute kernel or redistribute static on the host. The daemon does not rewrite kernel routes directly.
- Only BGP-capable VMs get a neighbor and inbound policy on the local host. VIPs are advertised by FRR inside the VM. Do not add VIPs to the host's `network` statements.
- Managed scope is IPv4 unicast, the default VRF, and fixed /32 addresses on explicitly configured bridges. LXC, DHCP, IPv6 VM routes, IPAM, NAT, VRRP election, conntrack sync, and L2 extension are out of scope. Keep the existing IPv6 link-local Leaf connections.
- Do not introduce a dedicated central controller, distributed database, or custom leader election. Assume Proxmox HA fencing. Do not guarantee zero-downtime migration or exclusive ownership during partitions.

## 2. Network and Responsibilities

| Object | Managed by | Example |
|---|---|---|
| inband0 / inband1 | Existing host configuration | BGP unnumbered with Leaf, equal-cost IPv4 default |
| Host representative IP | Ansible | Plan to move pve01's 10.66.12.38/32 from lo to vmbr_bgp |
| VM Gateway | Ansible | 10.66.100.1/32, 02:00:00:00:00:01 on each host's isolated vmbr_bgp |
| VM fixed IP | Proxmox ipconfigN | Authorized /32 in 10.66.100.0/24 |
| Fixed IP forwarding and advertisement | pve-routed → FRR | `ip route` and `network` |
| VIP | Keepalived and FRR in the VM | e.g. 10.66.101.100/32 |
| Peer authorization and receivable VIPs | Administrator | Allowlist per VMID and NIC |

Each bridge has no physical ports and is not connected between hosts. VMs ARP-resolve the common gateway, and the host forwards at L3. The preferred source for the host's default route is 10.66.12.38. Do not add host SNAT to normal forwarded packets. If a VM performs SNAT, return traffic to the VIP follows the route learned from the MASTER.

On the host, configure IPv4 forwarding, suppress ICMP redirects for same-bridge hairpin routing, align asymmetric routing and `rp_filter`, and allow forwarded traffic in the firewall separately. Do not advertise the common gateway into the fabric. Verify representative IP relocation, PVE bridge naming, and impact on existing BGP sources and management connectivity before rollout. The daemon does not change these settings.

## 3. Example Input

Ordinary VM 101 becomes managed with only these settings:

```ini
net0: virtio=BC:24:11:AA:BB:01,bridge=vmbr_bgp
ipconfig0: ip=10.66.100.11/32,gw=10.66.100.1
```

Router VM 201 uses the following. VM 202 has a different fixed IP and is allowed to take over the same VIP.

```ini
net0: virtio=BC:24:11:AA:CC:01,bridge=vmbr_bgp
ipconfig0: ip=10.66.100.21/32,gw=10.66.100.1
tags: bgp-peer
```

Example configuration `/etc/pve-routed/config.yaml`:

```yaml
mode: dry-run
proxmox:
  node: auto
  endpoint: https://pve01.example.invalid:8006
  token_file: /etc/pve-routed/api-token
  ca_file: /etc/pve/pve-root-ca.pem
events:
  tap_pattern: '^tap([0-9]+)i([0-9]+)$'
  qemu_source: auto
  debounce: 20ms
  queue_capacity: 4096
  api_concurrency: 8
reconcile:
  inventory_interval: 10s
  transition_interval: 100ms
  transition_burst: 5s
  transition_backoff_max: 1s
  full_interval: 30s
  config_cache_ttl: 10s
  retry_min: 1s
  retry_max: 30s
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
  - vmid: 202
    nic: net0
    allowed_prefixes: [10.66.101.100/32]
    maximum_prefix: 1
metrics:
  listen: 127.0.0.1:9810
```

Distribute the same authorization policy to all migration targets. Host ASN and peers are node-specific. Do not duplicate the list of VM fixed IPs in the configuration. Reject unknown keys, duplicate keys, overlapping pools, reserved IPs, and invalid ASNs, prefixes, or identifiers. The host representative IP and gateway are always out of scope. A BGP tag alone does not authorize a peer. Even without authorization, manage routes for valid fixed IPs.

## 4. Discovery and Applied Configuration

Use the local PVE API through a read-only client with TLS verification. The endpoints below are candidates. Capture the API schema and responses for the target version in Phase 0 and turn them into test fixtures.

| API | Purpose |
|---|---|
| `GET /cluster/resources?type=vm` | Cluster placement, ownership before and after migration |
| `GET /nodes/{node}/qemu` | Local candidate list |
| `GET /nodes/{node}/qemu/{vmid}/config?current=1` | Current `netN`, `ipconfigN`, `tags`, `lock`, `digest` |
| `GET /nodes/{node}/qemu/{vmid}/status/current` | Available runtime information such as `status`, `qmpstatus`, `PID` |

- Join `netN` and `ipconfigN` with the same index. Avoid substring matching; handle options in any order, multiple NICs, and multiple tags. Exclude templates, other bridges, `link_down=1`, missing fixed IP, DHCP, non-/32 prefixes, and `cicustom` network overrides, and show the reason. Allow an omitted gateway for NICs without a default route; when specified, validate against the common value.
- Compare fixed IP duplicates cluster-wide by VMID and NIC. Merge dual observations of the same VM during migration. For conflicts between different VMs, hold new acquisition and do not replace an existing confirmed owner. Hold new acquisition when the duplicate-check inventory is incomplete.
- Normally refetch only the VM targeted by an event. Use a cluster IP index for duplicate detection, built at startup and updated incrementally. Hold new acquisition if the index is incomplete. Invalidate the cache on placement, execution generation, or NIC changes.
- Track the previous owner VM in case the old node's API becomes unreachable. Do not conclude stop or migration success solely from disappearance from the node list, 404, `lock`, or PID presence. When needed, compare VMID, PID, and start time with read-only process information on the host. Do not interfere with PVE's QMP management.

### Changing the IP of a Running VM

Cloud-Init network fields are the desired-state source of truth. `current=1` and the configuration digest are not proof of guest application. The initial version supports changes while stopped and applies them on the next cold boot. Report running IP changes as drift and keep the old IP route. Reflect administrator revocation of peer authorization immediately.

On startup, atomically save the adopted VMID, NIC, MAC, bridge, IP, configuration digest, and execution generation to a small state file. Store local ownership records in `/var/lib/pve-routed/`. To restore the old IP during migration, choose a way to make the applied snapshot readable on the destination in Phase 0. Candidate: a dedicated directory on existing shared storage. Do not write frequently to pmxcfs.

During initial rollout, list running VMs as adoption candidates in dry-run. If unapplied changes are suspected without a shared record, or migration cannot be distinguished from cold boot, do not guess and switch to the new IP; hold. If the shared method cannot be established, document running-change migration as unsupported and test it separately from normal migration. Also test event loss and stop/restart completing between audits.

### 4.1 Event-Driven Implementation Contract

**When a TAP is discovered, start QEMU monitoring immediately without waiting for the next periodic sync.** Link notifications and QEMU events are triggers for re-evaluation. Advertisement and withdrawal must always go through the ownership decision in Section 5. Use Linux Netlink read-only.

```mermaid
flowchart TD
    N["Detect TAP via rtnetlink"] --> M["Correlate VMID and NIC"]
    M --> W["Start QEMU monitor per execution generation"]
    M --> Q["Per-VMID queue"]
    W --> E["QEMU events / process exit"]
    E --> Q
    A["Startup enumeration / repair missing"] --> M
    Q --> S["Refetch placement, runtime state, NIC"]
    S --> D{"Decide ownership"}
    D -->|Confirmed| R["Apply FRR diff"]
    D -->|Transitioning| T["Recheck only this VM"]
    T --> Q
```

#### LinkWatcher and Startup Restoration

1. Subscribe to `RTNLGRP_LINK` in the host network namespace. In Go, consider `vishvananda/netlink`'s `LinkSubscribeWithOptions` etc.; choose an implementation that can monitor receive errors.
2. After subscribing, enumerate links and process notifications that arrive during enumeration. Attach the same monitoring to existing TAPs. Reconcile with previous ownership records and leftover FRR configuration, and find stopped VMs with no TAP.
3. Treat `RTM_NEWLINK` as both creation and attribute change. Tentatively derive VMID and NIC index from the name, and validate against PVE `netN`, MAC configuration, target bridge, and actual link structure. Do not require the TAP MAC to equal the guest MAC. Test connections through `fwbr` etc. when the firewall is enabled; do not require the TAP master to be directly `vmbr_bgp`.
4. For `RTM_DELLINK`, re-evaluate using the pre-deletion mapping. Distinguish NIC hot-unplug from VM termination. If other NICs remain, keep their routes and monitoring. Do not withdraw the entire VM on a delete notification or transient carrier down. Withdraw only the affected NIC when disconnection is confirmed in the actual topology.
5. On `ENOBUFS`, receive channel close, queue overflow, or enumeration interruption, set an incomplete-sync flag. Resubscribe as needed and immediately re-enumerate and full-sync. Bulk withdrawal based on an incomplete list is forbidden.

#### QEMUWatcher Start and Exit

- Right after TAP creation, PID, QMP, and placement may be unknown. Start monitoring and the initial state fetch in parallel, and retry only the target VM if not ready. Do not give up monitoring just because the config API on the destination still points to the old node.
- The monitoring key is the tuple of local VMID, PID, and process start time. Multiple TAPs share one monitor. Because ifindex and VMID are reused, cancel the old monitor on generation change and discard old callbacks. Release FDs, timers, and goroutines on VM exit, confirmed out-of-scope, or daemon shutdown. Continue confirming withdrawal of old configuration in the queue after monitor exit.
- **First candidate: independent QMP event path.** In Phase 0, investigate a public event path in the target PVE or an independently usable QMP monitor. If an independent path exists, implement the actual subscription adapter. For a dedicated socket, initialize in order: greeting, `qmp_capabilities`, event reception start, `query-status`. Route response IDs and asynchronous notifications separately. Re-read current state immediately after connect and reconnect so RESUME or state changes before subscription are not lost.
- Send RESUME, STOP, SHUTDOWN, RESET, MIGRATION, and supported NIC change events to the queue. Measure MIGRATION delivery conditions and do not change capabilities that affect other management clients. STOP can occur on pause too. Do not conclude stopped solely from SHUTDOWN or EOF.
- **Do not occupy the existing QMP socket used by PVE.** Hijacking `qmeventd`, patching PVE, or automatically modifying VM `args` is forbidden. If no independent subscription path is available, open a pidfd on the verified local QEMU PID and receive exit notification via epoll etc. pidfd does not notify RESUME or migration. In that case, still implement state checks right after TAP events and short rechecks during transitions. Show monitoring degradation when the PID cannot be verified.
- `auto` selects an available method per VM. On QMP disconnect, re-evaluate immediately, compensate with exit monitoring and short rechecks, and reconnect with backoff. Record actually subscribed features, required additional settings, and fallback latency in the implementation report. Do not declare completion with only short-interval polling of all VMs.

#### Queue and Timing

- The receive loop must not wait for PVE API or vtysh. Coalesce notifications per VMID so processing starts within at most 20 ms from the first notification. Additional notifications during processing are re-enqueued as dirty. Do not wait for coalescing on exit or migration-complete notifications. Serialize FRR writes.
- During transition, recheck only the target VM at 100 ms intervals for the first 5 s, then back off up to 1 s. Stop after confirmation. On API failure, prefer normal failure backoff. Limit concurrency so long migrations do not block other VMs.
- Detect Cloud-Init, tag, and placement changes without notifications via a 10 s audit. Run a full FRR diff every 30 s, and immediately on FRR recovery or detection of missed receives. These are tunable initial values, not communication outage guarantees.

## 5. Route Ownership and Live Migration

For each VM, compare runtime state and cluster placement and decide as follows. Verify on real systems whether QEMU state names appear verbatim in the PVE API.

| Observation | Decision | Action |
|---|---|---|
| Placement local, running, config valid | Active | Create fixed route and required Peer |
| Copying on source, guest continues running | MigratingOut | Keep existing configuration |
| Destination `inmigrate`, boot preparation | Preparing | Prohibit new advertisement and Peer creation |
| `postmigrate` confirmed on source, or local execution exit confirmed | Released | Withdraw old configuration even if placement display lags |
| Destination running and local placement confirmed | Active | Reconfigure the same fixed IP |
| Migration cancelled, original guest resumes | Active | Keep or restore source configuration |
| Stop or delete confirmed | Stopped | Delete managed objects only |
| paused, unknown state, API failure, contradiction | Unknown | Hold new acquisition, keep existing state, recheck and warn |

The source continues QEMU monitoring during normal operation. Destination TAP creation is not notified to the source. If QMP is unavailable on the source, re-evaluate immediately on local process exit or TAP deletion. Measure the withdrawal delay from migration completion to old process exit separately. The destination does not advertise while the TAP is UP but still `inmigrate`.

Distinguish a temporary pause where the old guest may resume from migration completion. Withdrawal on the source and advertisement on the destination proceed independently. Measure both dual advertisement and no-route windows. If only the old host's daemon stops, FRR may keep stale routes. Add systemd auto-restart and external monitoring, and provide a procedure for operators to check and withdraw old advertisements of the affected prefix when the anomaly persists.

## 6. Division of FRR Configuration

### 6.1 Base Configuration Managed by Ansible (excerpt)

Enable `staticd`, `zebra`, and `bgpd`. Preserve the existing Leaf configuration, and use outbound filters so only approved host IPs, VM fixed /32s, and authorized VIPs are advertised. Prevent unintended re-advertisement of the common gateway, default routes, or routes learned via other nodes.

```frr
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
```

A common `local-as` unifies the peer ASN seen by VMs. Verify peer-group and per-neighbor policy inheritance and override, and /32-to-/32 peering on the target FRR. The VM needs a link-scope /32 route to the gateway and a default via that gateway. Verify in both Cloud-Init output and the actual guest FIB that equivalent on-link configuration is established.

### 6.2 Configuration Generated by the Daemon

The following is an example for VM 201. For ordinary VMs, generate only `ip route` and `network` in `address-family`. Validate configuration step by step; do not assume atomic bulk application.

```frr
ip route 10.66.100.21/32 vmbr_bgp tag 42000
ip prefix-list PVER-201-0 seq 10 permit 10.66.101.100/32
route-map PVER-201-0 permit 10
 match ip address prefix-list PVER-201-0
!
router bgp 65101
 neighbor 10.66.100.21 peer-group PVE-VM
 neighbor 10.66.100.21 description pve-routed-vm201-net0
 address-family ipv4 unicast
  network 10.66.100.21/32
  neighbor 10.66.100.21 route-map PVER-201-0 in
  neighbor 10.66.100.21 maximum-prefix 1
 exit-address-family
```

The deletion example is below. Omit items that are already absent.

```frr
router bgp 65101
 no neighbor 10.66.100.21
 address-family ipv4 unicast
  no network 10.66.100.21/32
 exit-address-family
exit
no route-map PVER-201-0
no ip prefix-list PVER-201-0
no ip route 10.66.100.21/32 vmbr_bgp tag 42000
```

**Always issue `no network` explicitly.** `import-check` only verifies RIB existence; it does not check VM ownership. The bridge does not necessarily go down when a VM stops.

### 6.3 Peers and VIPs

- Peer creation requires Active, the target NIC, the `bgp-peer` tag, and administrator authorization for VMID/NIC. Individual prefixes must be exact /32; without authorization, reject both send and receive. Do not accept default or other VMs' fixed IPs from a VM.
- Verify that the peer source and the VIP received next hop match that VM. Restrict TCP/179 traffic to and from VMs to legitimate sources on the target bridge without disturbing Leaf sessions. Reflect assigned fixed IPs and authorized SNAT VIPs in VM source control.
- The Router VM establishes eBGP with the common gateway and advertises only the VIP held by Keepalived using prefix-list-scoped `redistribute connected` etc. Verify unicast VRRP IP protocol 112, TTL, and bidirectional reachability. The host does not elect the VIP MASTER.
- During migration, guest TCP state remains; measure BGP reconnect and VIP recovery separately from the fixed IP. If both VMs become MASTER, SNAT return traffic may be split. Detect dual advertisement. Conntrack sync to preserve existing sessions is a separate design.

## 7. Differential Sync and Failure Handling

1. A single write loop collects placement, applied configuration, and runtime state. Distinguish Active, Released, and Unknown per VM; never treat a fetch failure as an empty set.
2. Split Desired State into StaticRoute, Network, Peer, and Policy. Fetch FRR running-config and operational JSON; evaluate configuration existence separately from actual forwarding and advertisement.
3. Reconcile ownership records with actual configuration. Identify Static Route by tag, bridge, and pool; Peer by group and description; policy by dedicated name; network by dedicated pool and ownership record. Do not auto-adopt pre-existing configuration on first run. On conflict with manual configuration, hold only the affected VM's changes.
4. Before each operation, recheck execution generation and placement. Atomically record creation intent locally so recovery after a crash reloads it. Delete only when there is evidence that the object is managed.
5. Withdrawal order: stop and delete Peer, confirm routes from that Peer, `no network`, delete unnecessary policy, delete Static Route. If a VIP remains from another Peer, check only the old Peer's path. Warn on timeout; do not block withdrawal of an independent fixed IP.
6. Creation order: install Static Route, confirm in Zebra and kernel FIB that the target /32 points to the correct bridge, then install `network`. Prepare per-neighbor policy, add the Neighbor to the default-deny Peer Group, and apply the individual restriction. Never temporarily widen the permitted range during a policy change.
7. Recheck configuration, FIB, locally originated BGP routes, Peers, and transmission state to Leaf. Do not delete and recreate just because a Peer is not established. Zero diff means zero writes. On partial failure, refetch and retry only the diff.

Run `vtysh` via Go `exec.CommandContext` with separate arguments. Do not use shell expansion; type-validate input; check timeout, exit code, CLI errors, and read-back after apply. Do not use `write memory`, full overwrite of configuration files, or clearing all BGP sessions. Share an operational lock with Ansible reload so they do not write concurrently; full-sync after recovery.

| Failure | Behavior |
|---|---|
| PVE API partial failure | Keep current state for the affected VM. Process independently confirmed stops or revoked authorization. |
| FRR restart or reload | Assume loss of dynamic configuration; full-sync after recovery detection. Record outage during restart. |
| pve-routed restart | Do not withdraw everything on shutdown. Reconstruct from ownership records and actual configuration. |
| Invalid configuration | Disable writes at startup; on reload keep the last good configuration. |
| Bridge disappearance or wrong FIB | Stop new advertisement; withdraw advertisements for managed objects with confirmed local forwarding failure. |
| Cluster partition or dual execution | Hold new ownership and warn. Recover after confirming the HA fencing result. |

## 8. Implementation Structure and Operations

- Place `cmd/pve-routed` and `cmd/pve-routedctl`. Under `internal`, split into `events` (rtnetlink, QMP, pidfd), `watchers` (monitor generation), `workqueue`, `config`, `proxmox`, `controller`, `frr`, `state`, `metrics`, and `control`.
- Make `LinkSource`, `QEMUEventSource`, `ProcessExitSource`, `Discovery`, FRR read/apply, state store, and `Clock` interfaces. Make diff calculation a side-effect-free function so plans and ordering can be verified from input fixtures.
- The CLI provides `validate`, `diff`, `vm list`, `route list`, `peer list`, `explain VMID`, and `reconcile`. `explain` includes the decision reason, desired IP, applied IP, placement, QEMU state, monitoring method, execution generation, last event and re-evaluation reason, FIB, advertisements, and Peers. Manual sync is optional and is not required for daily operation.
- `dry-run` does not change FRR, PVE, or ownership records. Prevent multiple instances with systemd and set `Restart=on-failure`. Separate `vtysh` privileges and API read privileges; do not log credentials.
- Log JSON with `node`, `vmid`, `nic`, `prefix`, `action`, `reason`, and `duration`. Expose Prometheus metrics for last success time, sync duration and failures, expected vs actual route counts, Peer count and established count, conflicts, drift, Unknown duration, event counts by type, receive drops, VMs by monitoring method, reconnects, queue depth, and event-to-FRR latency. Make them available to Datadog OpenMetrics.
- Deliverables: deb package, systemd unit, configuration example, Ansible rollout example, and failure recovery procedure. On removal, list owned objects with `dry-run` and clean up in order Peer, network, Static Route with an explicit removal operation. Stopping the service alone does not remove them.

## 9. Development Order and Acceptance Tests

| Phase | Implementation and verification | Completion criteria |
|---|---|---|
| 0 | Record PVE, FRR, and Cloud-Init behavior in a 2-node test environment | Record versions; TAP, QMP, pidfd, and PVE API timelines; availability of independent QMP and no impact on normal PVE operations; configuration syntax; ARP to gateway; /32 eBGP; method to identify guest applied configuration |
| 1 | LinkWatcher, QEMUWatcher, queue, Discovery, state decision, diff, dry-run | Reproduce multiple NICs, excluded VMs, duplicates, fetch failures, and running changes in fixtures; zero writes |
| 2 | Static Route and network | On start, /32 appears in FIB and Leaf; on stop, both disappear. Zero unnecessary updates on repeated sync and daemon restart |
| 3 | Peer and policy | Only authorized VMs establish; learn only allowed VIPs. After MASTER change, SNAT return traffic reaches the new MASTER |
| 4 | Migration and HA | Verify success, cancel, failure, daemon restart during migration, and HA restart. No managed objects remain on the old host after convergence |
| 5 | Failure, packaging, and monitoring | No bulk withdrawal on API failure; recovery after FRR reload; preserve existing Leaf configuration and manual routes; deb install and removal |

### Required Event-Driven Tests

- Stop the audit timer only in tests; verify TAP creation to monitoring start, destination execution start, and withdrawal on stop. Separate QMP and pidfd fallback, and record whether the event or short recheck triggered convergence.
- Replay TAP before PID, RESUME before subscription, daemon restart during migration, migration completion right after QMP disconnect, and migration cancel with the old VM resuming. Never advertise from the destination during migration.
- Test multiple NICs, firewall enabled, single NIC deletion, duplicate and reversed notifications, immediate restart of the same VMID, and ifindex reuse. Old-generation events must not delete new routes; there must be no duplicate monitors or FD leaks.
- Inject missed notifications, queue saturation, and Netlink reconnect. Recover by re-enumeration and repair even undetectable misses via periodic audit. Use Go's race detector and a fake clock for repeated tests.

On real-machine tests, synchronize time on the source and destination hosts and Leaf, and record continuous reachability, route overlap and missing durations, fixed IP outage, BGP re-establishment, VIP recovery, and API load. Timers are initial values; do not set an unagreed outage SLA. If real machines are unavailable, proceed with fixture and isolated FRR tests and report what is unverified on real machines.

Example verification commands. On the Leaf, check the selected route and all paths for the same prefix according to the platform.

```bash
qm config 201 --current
qm cloudinit dump 201 network
ip -4 route show exact 10.66.100.21/32
ip neigh show dev vmbr_bgp
vtysh -c 'show running-config'
vtysh -c 'show ip route 10.66.100.21/32 json'
vtysh -c 'show bgp ipv4 unicast 10.66.100.21/32 json'
vtysh -c 'show bgp ipv4 unicast 10.66.101.100/32 json'
vtysh -c 'show bgp neighbors json'
```

## 10. References

- [rtnetlink(7)](https://man7.org/linux/man-pages/man7/rtnetlink.7.html)
- [pidfd_open(2)](https://man7.org/linux/man-pages/man2/pidfd_open.2.html)
- [QMP protocol](https://www.qemu.org/docs/master/interop/qmp-spec.html)
- [Proxmox VE Administration Guide](https://pve.proxmox.com/pve-docs/pve-admin-guide.html)
- [Proxmox VE API Viewer](https://pve.proxmox.com/pve-docs/api-viewer/)
- [QEMU QMP Reference — RunState](https://www.qemu.org/docs/master/interop/qemu-qmp-ref.html#enum-QAPI-schema.RunState)
- [FRR Static Routing](https://docs.frrouting.org/en/latest/static.html)
- [FRR BGP](https://docs.frrouting.org/en/latest/bgp.html)
- [FRR VTY shell](https://docs.frrouting.org/en/latest/vtysh.html)

This document serves as both implementation instructions and a verification plan. Validate configuration examples on the target versions before adopting them, and include test results, changes, unverified conditions, and recovery procedures in the implementation report.

## 11. Implementation Decisions (Addendum)

- Duplicate fixed IPs on the same bridge are detected by pve-routed and resolved first-wins. An existing owner is not replaced by a new VM. Among new conflicts, prefer the VM with the earlier start (larger uptime), then lower VMID/NIC. After the owner stops or releases, the waiting VM acquires on the next sync. A VM held as duplicate is shown as `duplicate` with the reason and owner in `explain`.
- Configure allowed IPv4 source ranges from VMs per network with `source_accept_ranges`. If omitted, use the union of `fixed_pool` and `bgp.vip_pool`. Configured ranges must include `fixed_pool` and all `bgp_peers.allowed_prefixes`. The host generates a policy that drops VM TAP IPv4 packets whose source is outside the ranges.
- The development environment uses live nodes 172.20.4.178–185. Do not perform operations that reboot nodes, disconnect the network, or affect running VMs. The initial implementation is limited to read-only API access and dry-run.

## 12. PVE SDN Compatibility

PVE SDN apply has two effects that matter to pve-routed:

1. It regenerates only `/etc/network/interfaces.d/sdn` and then runs `ifreload -a` (`PVE::API2::Network::SDN` and `PVE::API2::Network`). A bridge defined persistently in `/etc/network/interfaces` or another sourced file under `/etc/network/interfaces.d/` is not deleted by SDN apply. A bridge defined only in `/etc/network/interfaces.d/sdn`, or created only at runtime with `ip link`, can be lost. Define `vmbr_bgp` in a separate file such as `/etc/network/interfaces.d/pve-routed`, and keep `source /etc/network/interfaces.d/*` in `/etc/network/interfaces`.
2. If PVE SDN manages FRR (controllers, fabrics, route-maps, prefix-lists, zone routes, or `/etc/frr/frr.conf.local`), SDN apply regenerates `/etc/frr/frr.conf` and reloads or restarts FRR. The Ansible-managed base configuration must therefore live in `/etc/frr/frr.conf.local` so SDN merges it. pve-routed's dynamic configuration is lost on FRR reload; the daemon detects the difference on the next reconcile and re-applies it. Avoid writing `/etc/frr/frr.conf` directly while SDN FRR is active.

`pve-routedctl preflight` checks that each configured bridge is persistently defined outside the SDN-managed file, has no physical ports, and that the FRR base configuration is SDN-safe. Active mode refuses to start when preflight reports an error.

### 12.1 Phase 0 Finding on PVE 9.3.1 QMP

On PVE 9.3.1, QEMU is started with a main QMP socket at `/run/qemu-server/<vmid>.qmp` and a separate `qmp-event` chardev connected to `/var/run/qmeventd.sock`. qmeventd consumes the event stream, and there is no public independent QMP event subscription endpoint by default. Sharing the main QMP socket risks interfering with PVE management clients, so `events.qemu_source: auto` with an empty `events.qmp_socket` uses the pidfd fallback. QMP is only used when `events.qmp_socket` is explicitly configured after verification in the target environment.

### 12.2 Phase 0 Verification on FRR 10.6.1

The base and dynamic FRR configuration was applied in an isolated mount and network namespace on a PVE 9.3.1 node (FRR 10.6.1, no host network or FRR service changes). Results:

- The base configuration (peer-group with `local-as`, `import-check`, route-map) and the generated static route, prefix-list, route-map, and neighbor configuration were accepted.
- `show ip route 10.66.100.21/32 json` returns an array under the prefix key; the nexthop contains `interfaceName: "vmbr_bgp"`, `fib: true`, and `active: true`.
- `show bgp ipv4 unicast 10.66.100.21/32 json` returns `paths` with `valid: true`, `local: true`, and a `bestpath` object. After removal, a transient path with `valid: false` and `removed: true` can appear before the object becomes `{}`.
- Removal with `no neighbor`, `no network`, `no route-map`, `no ip prefix-list`, and `no ip route ... tag ...` removes the running config immediately, while FIB/BGP operational state converges asynchronously. pve-routed therefore retries operational verification for up to 3 seconds after apply.
- Real FRR 10.6.1 running-config output is captured in `internal/frr/testdata/running-config.txt` as a regression fixture.

### 12.3 Phase 0 Verification: Cloud-Init and Keepalived VRRP

- Cloud-Init 25.1.4 `devel net-convert` with a `/32` static address and gateway produces `GatewayOnLink=yes` for systemd-networkd. The ENI renderer emits `address 10.66.100.11/32` and `gateway 10.66.100.1` without an explicit on-link route in the file.
- ifupdown2 3.3.0 was verified in an isolated namespace: applying that ENI file creates `default via 10.66.100.1 dev eth0 proto kernel onlink` and successfully pings the gateway. Reproducible script: `scripts/phase0-ifupdown2-isolated.sh`.
- Keepalived 2.3.3 unicast VRRP was verified in an isolated four-namespace L3 topology: two VMs with `/32` addresses, common gateway `10.66.100.1/32`, and separate host namespaces. VRRP protocol 112 worked over L3; VIP `10.66.101.100/32` was initially held by the MASTER and moved to the BACKUP after stopping the MASTER. The reproducible script is `scripts/phase0-vrrp-isolated.sh`.
- The VRRP test also confirmed that keepalived uses `/run/vrrp.pid`; separate instances on the same host require separate mount/runtime directories. In production each VM has its own guest root, so this only affects test isolation.

### 12.4 End-to-End Isolated Verification

The real `pve-routed` binary was run in active mode against real FRR 10.6.1 and a fake PVE API inside a private mount and network namespace on a PVE 9.3.1 node:

- Running VM 201 with `bgp-peer` produced an 18-line FRR plan, applied it, verified the FIB (`interfaceName: vmbr_bgp`) and BGP path (`valid: true`), and persisted state with outcome `advertise`.
- Changing the VM to stopped produced an 11-line withdrawal plan; running-config lost the neighbor/network/route, FIB and BGP JSON became `{}`, and state recorded `withdraw`.
- No host `/etc/frr`, `/run/frr`, network interface, or FRR service was modified. Reproducible script: `scripts/phase0-end-to-end-isolated.sh`.

### 12.5 Real PVE API Verification

The read-only PVE API client was verified against the live GC2 cluster on PVE 9.3.1 using a temporary `PVEAuditor` user/token that was removed immediately afterward:

- Fixed the API base path to `/api2/json` and response unwrapping for `{"data": ...}`.
- `pve-routedctl discover` fetched all 42 cluster VMs with `complete=true`, 0 errors; all existing VMs were correctly excluded because their addresses are `/23`, not `/32`.
- `pve-routedctl vm list` displayed real VM names, nodes, and running states.
- The temporary user, ACL, and token were removed after the test.

### 12.6 Host FRR and VM FRR eBGP/VIP Verification

An isolated two-FRR test verified the BGP-facing part of the design:

- Host FRR (AS 65101 with `local-as 65200 replace-as`) peered with a VM FRR in a separate network namespace (AS 65300, fixed IP `10.66.100.21/32`, common gateway `10.66.100.1/32`).
- The session reached `Established`.
- An unauthorized prefix (`10.66.101.200/32`) was rejected by the per-neighbor prefix-list and did not appear in BGP or FIB.
- The authorized VIP (`10.66.101.100/32`) was accepted, appeared in host BGP with AS 65300, and installed in the FIB via `10.66.100.21` and `vmbr_bgp`.
- Reproducible script: `scripts/phase0-ebgp-isolated.sh`.

### 12.7 Shared Snapshot Acceptance Test

The multi-node simulation test `TestAcceptanceSnapshotDriftAndMigration` verifies:

- initial adoption writes the applied IP/digest to the shared snapshot
- a running config IP change is reported as drift and the old applied IP remains advertised
- live migration to another node uses the shared snapshot (old IP), not the new config IP
- stopping the VM refreshes the snapshot to the configured IP for the next cold boot
- cold boot advertises the new IP and clears the drift

### 12.8 LinkWatcher Runtime Verification

`pve-routedctl watch-links` was run in an isolated network namespace on PVE 9.3.1. Creating and deleting `tap101i0` produced `resync`, `new` (VMID 101, NIC 0), and `delete` (VMID 101, NIC 0) events through rtnetlink. Reproducible script: `scripts/phase0-linkwatcher-isolated.sh`.

### 12.9 Debian Package Build Verification

`packaging/deb/build.sh` was run on PVE 9.3.1 with prebuilt Linux amd64 binaries. `dpkg-deb --info` and `dpkg-deb --contents` verified the package metadata, conffile, systemd unit, binaries, and documentation. The temporary build directory was removed afterward. CI additionally builds the package inside a Debian 13 (`trixie`) container, and release binaries are built with `CGO_ENABLED=0`.

Supported platform: Proxmox VE 9.x, based on Debian 13 (`trixie`). The reference verification environment is PVE 9.3.1 / Debian 13.8 / FRR 10.6.1. Proxmox VE 8.x / Debian 12 (`bookworm`) is out of scope.

### 12.10 Resident Daemon Event Loop Verification

The resident `pve-routed` daemon (not `-once`) was verified in an isolated namespace with real FRR 10.6.1 and a fake PVE API. The inventory and full intervals were set to 1 hour so convergence had to come from the event path:

- Initial stopped VM: no route.
- API state changed to running and `tap201i0` created: LinkWatcher event -> debounce -> reconcile -> route installed.
- API state changed to stopped and `tap201i0` deleted: LinkWatcher delete event -> immediate reconcile -> route withdrawn.
- Daemon log recorded both `advertise` and `withdraw` decisions.
- SIGHUP with an invalid config was rejected while keeping the existing route; a valid config reload succeeded.
- pidfd path: a live process was used as the VM PID, then the API state changed to stopped without deleting the TAP; killing the process triggered an immediate withdrawal via the process-exit event.
- Reproducible script: `scripts/phase0-daemon-isolated.sh`.

### 12.11 Source Guard nftables Verification

`pve-routedctl source-guard -apply` was verified in an isolated network namespace with real `nft`:

- A TAP-like veth interface and allowed source `10.66.100.11/32` could ping the gateway before and after applying the table.
- A source outside `source_accept_ranges` (`192.0.2.1/32`) was dropped after applying the table.
- The generated `table inet pve_routed` contained the per-TAP rule.
- Explicit cleanup (`source-guard -cleanup -apply`) removed the table and restored connectivity for the previously dropped source.
- Reproducible script: `scripts/phase0-sourceguard-isolated.sh`.

### 12.12 Real Proxmox VM Acceptance Test

An end-to-end acceptance test was performed on the live GC2 management cluster using the two empty nodes `gc2-mgmt-0003` and `gc2-mgmt-0006` (PVE 9.3.1 / Debian 13 / FRR 10.6.1):

- The Ansible role was run first with `--check --diff`, then in two real stages: package/config/bridge/FRR base config, followed by `ifup vmbr_bgp`, FRR start, sysctl application, and `pve-routed` service start. The role also supports `pve_routed_frr_config_path` for non-SDN FRR deployments.
- A test VM (VMID 19001, Debian 13 template clone) was configured with `10.66.100.21/32` and gateway `10.66.100.1`, bridge `vmbr_bgp`, and tag `bgp-peer`.
- Starting the VM triggered `advertise`; FRR installed the `/32` static route via `vmbr_bgp`, originated the BGP local path, and the guest received `10.66.100.21/32` with an on-link default route. Ping and SSH to the guest succeeded.
- Live migration to `gc2-mgmt-0006` (`qm migrate --online --with-local-disks`) succeeded. The source kept ownership during the migration lock and then withdrew; the destination advertised the route and the guest remained reachable. A no-route gap of about 8 seconds was observed between migration completion and destination advertisement because the destination TAP existed before the moved config became visible and no transition state had been created yet.
- HA was tested by adding `vm:19001` as an HA resource, stopping it via the HA CRM, and starting it again with `ha-manager set --state started`: the route was withdrawn and re-advertised correctly.
- The test VM, HA resource, package, bridge, FRR config, sysctl, temporary token/user, and temporary files were removed afterward. The cluster HA stack was left disarmed with watchdogs released.
