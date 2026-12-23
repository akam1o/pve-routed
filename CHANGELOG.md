# Changelog

## 0.2.2 - 2026-12-23

### Fixed

- The Ansible role sysctl template now sets `net.ipv4.conf.<bridge>.forwarding = 1` explicitly. `net.ipv4.ip_forward = 1` does not update existing bridge interfaces, so a bridge created before sysctl ran could remain at `forwarding=0` and drop guest return traffic.
- Host preflight now checks `net.ipv4.ip_forward` and per-bridge `net.ipv4.conf.<bridge>.forwarding` and reports disabled forwarding as an error.

### Documentation

- Documented PVE API token setup (`PVEAuditor` on the user and `--privsep 0`), guest default next-hop/excluded-address configuration, and per-bridge forwarding requirements.

## 0.2.1 - 2026-12-23

### Added

- BGP unnumbered Leaf-facing interface support in the Ansible role via `pve_routed_bgp_unnumbered_interfaces` and optional `pve_routed_bgp_leaf_route_map_out`.
- Isolated verification script for BGP unnumbered host/Leaf IPv4 `/32` route exchange over IPv6 link-local.

## 0.2.0 - 2026-12-23

### Changed

- Removed the `networks[].gateway` configuration field. L3 `/32` networking has no subnet/gateway concept; existing configs containing `gateway` are rejected as an unknown key.
- Removed gateway-related Ansible variables; the managed bridge is configured as `inet manual`.
- FRR VM peer `update-source` is emitted only when `pve_routed_frr_update_source` is set.
- Clarified architecture and README documentation for gateway-less `/32` networking.

## 0.1.1 - 2026-12-22

### Added

- Multiple fixed pools per bridge via `networks[].fixed_pools` (for example mixed `/24` and `/23` pools); legacy `fixed_pool` remains supported.
- Optional `networks[].gateway` and VM `ipconfigN` without `gw` for gateway-less `/32` networks.
- Sensible defaults for operational configuration sections: `mode`, `proxmox`, `events`, `reconcile`, `frr` paths/timeouts/tag, `metrics`, and `source_guard`.
- Automatic exclusion of gateway, network, and broadcast addresses for every fixed pool.
- `source_accept_ranges` defaults to all fixed pools plus `bgp.vip_pool`; `bgp_peers[].maximum_prefix` defaults to the allowed-prefix count.
- Ansible role can render a minimal config from variables and can skip package installation when no deb path is provided.

### Changed

- Metrics are enabled by default on `127.0.0.1:9810`; set `metrics.listen: off` to disable.
- Documentation reorganized from `docs/design.md` to `docs/architecture.md`; README rewritten.

## 0.1.0 - 2026-12-22

Initial release.

### Added

- Per-node `pve-routed` daemon and `pve-routedctl` management CLI.
- Read-only Proxmox VE API discovery with inventory cache and targeted refetch.
- Fixed IPv4 `/32` ownership tracking with same-bridge first-wins duplicate resolution.
- FRR static route, `network`, prefix-list, route-map, and neighbor configuration generation and diffing.
- `vtysh` apply without a shell, running-config read-back, and FIB/BGP operational verification.
- Read-only rtnetlink TAP watcher, per-VMID debounce queue, transition rechecks, and pidfd process-exit monitoring.
- Optional QMP event client (pidfd remains the default on PVE 9.3.1).
- Shared applied-IP snapshots with running-IP drift detection and cold-boot refresh.
- VM source IPv4 accept ranges and optional nftables source guard.
- Prometheus metrics endpoint.
- SIGHUP configuration reload with last-good fallback and active-mode preflight.
- Explicit `withdraw` operation with FIB/BGP verification and source-guard cleanup.
- systemd unit, Debian package build, Ansible role, and GitHub Actions CI/release packaging.
- Target platform: Proxmox VE 9.x / Debian 13 (`trixie`), Linux amd64 and arm64 packages.

### Known limitations

- Proxmox VE 8.x / Debian 12 is not supported.
- QMP event subscription is opt-in; pidfd is the default monitoring path.
- Same-bridge ARP spoofing is outside the control-plane ownership logic and requires host/VM trust or additional L2 filtering.
- In the real-VM acceptance test, live migration had a no-route window of about 8 seconds on the destination before the moved VM config became visible; tuning or additional TAP-triggered transition rechecks is a future improvement.
