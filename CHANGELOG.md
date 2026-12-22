# Changelog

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
