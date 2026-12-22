# pve-routed

A per-node daemon and management CLI for advertising fixed IPv4 `/32` addresses of QEMU VMs on Proxmox VE into an L3-only fabric from the host's FRR. See [docs/design.md](docs/design.md) for the design and [docs/operations.md](docs/operations.md) for rollout, failure handling, and withdrawal procedures.

## Supported Platforms

Proxmox VE follows a Debian release as its base OS. This project targets the Debian releases used by PVE 8 and PVE 9:

| Proxmox VE | Debian base | Package / CI status | Notes |
|---|---|---|---|
| PVE 8.x | Debian 12 (`bookworm`) | Package build is covered by CI in a Debian 12 container | FRR on PVE 8 is older than the FRR 10.6.1 verified on PVE 9; verify FRR syntax and JSON output on a PVE 8 test node before production |
| PVE 9.x | Debian 13 (`trixie`) | Verified on PVE 9.3.1 / Debian 13.8 with FRR 10.6.1 | Reference platform for the isolated Phase 0 checks |

Linux `amd64` is the primary target; `arm64` packages are also built. Binaries are built with `CGO_ENABLED=0` so the same package works on both Debian releases.

## Current Implementation Scope

- Strict configuration loading and validation (unknown keys, duplicate keys, overlapping pools, reserved IPs, `source_accept_ranges`, BGP peer authorization)
- Read-only Proxmox API client
- Parsing of `netN`, `ipconfigN`, `tags`, and `cicustom`, with reasons for excluded NICs
- Fixed IP ownership evaluation (first-wins duplicates on the same bridge; existing owners are not preempted)
- Generation and diff planning of desired FRR dynamic configuration (`static route`, `network`, prefix-list, route-map, neighbor)
- VM source IPv4 allow ranges (`source_accept_ranges`) and nftables rule rendering
  - optional host application with `source_guard.enabled: true` (disabled by default)
- Atomic persistence of local ownership records
- `vtysh` apply runner without a shell, and active-mode reconcile with FRR running-config diff and post-apply read-back verification
- Host preflight checks for PVE SDN coexistence (`/etc/network/interfaces`, `/etc/frr/frr.conf.local`)
- Read-only rtnetlink TAP watcher with per-VMID debouncing/coalescing (Linux)
- QEMU watcher keyed by VMID, PID, and process start time
  - pidfd process-exit monitoring by default
  - optional QMP event path when `events.qmp_socket` is configured (verify on PVE in Phase 0 before enabling)
- Inventory cache with targeted per-VM refetch on event triggers
- Short-interval transition rechecks (100 ms for the first 5 s, then 1 s backoff)
- Post-apply FIB (`show ip route ... json`) and BGP (`show bgp ipv4 unicast ... json`) verification
- Applied-IP snapshots on shared storage with running-IP drift detection
- Prometheus metrics endpoint (`/metrics`)
- CLI: `validate`, `preflight`, `phase0`, `discover`, `diff`, `snapshot`, `vm list`, `route list`, `peer list`, `explain`, `reconcile`, `withdraw`, `watch-links`
- systemd unit, deb build script (`make deb`), and Ansible role (`packaging/ansible/roles/pve_routed`)

Remaining before production rollout:

- final acceptance tests on real Proxmox VMs for live migration and HA restart

## Development Safety Constraints

The development environment consists of live nodes 172.20.4.178–185. Do not perform operations that reboot nodes, disconnect the network, or affect running VMs. At this stage, only read-only checks and dry-run are performed.

## PVE SDN Compatibility

PVE SDN apply rewrites `/etc/network/interfaces.d/sdn` and then runs `ifreload -a`. To keep `vmbr_bgp` intact:

- Define `vmbr_bgp` persistently in `/etc/network/interfaces` or another file under `/etc/network/interfaces.d/` (for example `/etc/network/interfaces.d/pve-routed`), never in `/etc/network/interfaces.d/sdn`.
- Ensure `/etc/network/interfaces` sources that file (`source /etc/network/interfaces.d/*`).
- Do not create the bridge only at runtime with `ip link`.
- When PVE SDN FRR features are used, keep the Ansible-managed base FRR config in `/etc/frr/frr.conf.local`; PVE SDN merges it into `/etc/frr/frr.conf` and reloads FRR. pve-routed re-applies its dynamic config on the next reconcile after the reload.

Run `pve-routedctl preflight` on the host to check these conditions.

## Build and Test

```bash
go test ./...
go run ./cmd/pve-routedctl validate -config examples/config.yaml
```

## Example Configuration

See [examples/config.yaml](examples/config.yaml). Configure the ranges of source IPs accepted from VMs as follows:

```yaml
networks:
  - bridge: vmbr_bgp
    gateway: 10.66.100.1
    fixed_pool: 10.66.100.0/24
    excluded_addresses: [10.66.100.0, 10.66.100.1, 10.66.100.255]
    source_accept_ranges:
      - 10.66.100.0/24
      - 10.66.101.0/24
    bgp:
      tag: bgp-peer
      peer_group: PVE-VM
      local_as: 65200
      remote_as: 65300
      vip_pool: 10.66.101.0/24
```

## Release Packages

Publishing a GitHub Release triggers `.github/workflows/release.yml`, which builds Linux `amd64` and `arm64` `.deb` packages, uploads them as workflow artifacts, and attaches the packages plus `SHA256SUMS` to the GitHub Release.

## License

Apache License 2.0. See [LICENSE](LICENSE).
