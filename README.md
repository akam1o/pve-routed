# pve-routed

`pve-routed` is a per-node daemon and management CLI for advertising fixed IPv4 `/32` addresses of QEMU VMs on Proxmox VE into an L3-only fabric. Each Proxmox host acts as an L3 ToR: VMs use `/32` addresses on an isolated bridge, while the host's FRR advertises VM routes and accepts authorized VIP advertisements from VM-resident FRR. The L3 `/32` model does not define a subnet or gateway concept.

See [docs/architecture.md](docs/architecture.md) for the architecture and [docs/operations.md](docs/operations.md) for rollout, reload, failure handling, and withdrawal.

## Features

- Read-only Proxmox VE API discovery with inventory cache and targeted refetch.
- Fixed `/32` route ownership with same-bridge first-wins duplicate handling.
- Generated FRR static routes, BGP `network` statements, prefix-lists, route-maps, and neighbors.
- BGP unnumbered Leaf-facing interfaces over IPv6 link-local via the Ansible role (`pve_routed_bgp_unnumbered_interfaces`).
- `vtysh` apply without a shell, running-config read-back, and FIB/BGP verification.
- Read-only rtnetlink TAP watcher, per-VMID debounce queue, transition rechecks, and pidfd process-exit monitoring.
- Optional QMP event client (pidfd remains the default on PVE 9.3.1).
- Shared applied-IP snapshots with running-IP drift detection.
- Optional nftables VM source guard from configured `source_accept_ranges`.
- Prometheus metrics endpoint.
- SIGHUP reload with last-good fallback and active-mode preflight.
- Explicit `withdraw` with FIB/BGP verification and source-guard cleanup.
- Debian package, systemd unit, Ansible role, and GitHub Actions CI/release packaging.

## Supported Platform

| Proxmox VE | Debian base | Status |
|---|---|---|
| PVE 9.x | Debian 13 (`trixie`) | Verified on PVE 9.3.1 / Debian 13.8 / FRR 10.6.1 |
| PVE 8.x | Debian 12 (`bookworm`) | Not supported |

Linux `amd64` is the primary target; `arm64` packages are also built. Binaries are built with `CGO_ENABLED=0`.

## Install

Download the `.deb` and `SHA256SUMS` from a GitHub Release:

```bash
sha256sum -c SHA256SUMS --ignore-missing
sudo apt install ./pve-routed_<version>_amd64.deb
pve-routed --version
pve-routedctl version
```

Build from source:

```bash
make build
make test
make deb
```

The deb is built for Linux amd64/arm64 and installs `/usr/bin/pve-routed`, `/usr/bin/pve-routedctl`, the systemd unit, and `/etc/pve-routed/config.yaml`.

## Quick Start

1. Review and edit `/etc/pve-routed/config.yaml`.
2. Validate config and host prerequisites:

```bash
pve-routedctl validate -config /etc/pve-routed/config.yaml
pve-routedctl preflight -config /etc/pve-routed/config.yaml
pve-routedctl phase0 -config /etc/pve-routed/config.yaml
```

3. Start in `mode: dry-run` and inspect behavior:

```bash
pve-routedctl discover -config /etc/pve-routed/config.yaml
pve-routedctl diff -config /etc/pve-routed/config.yaml -read-frr
pve-routedctl vm list -config /etc/pve-routed/config.yaml
pve-routedctl explain -vmid 201 -read-frr -config /etc/pve-routed/config.yaml
```

4. Switch to `mode: active`, start the service, and monitor:

```bash
sudo systemctl enable --now pve-routed
journalctl -u pve-routed -f
curl -s http://127.0.0.1:9810/metrics
```

5. Reload config without restarting:

```bash
sudo systemctl reload pve-routed
```

Invalid configs are rejected and the previous good config is kept.

## Configuration Example

Most operational settings have defaults. A minimal config needs only the host FRR ASN and the managed network:

```yaml
frr:
  asn: 65101

networks:
  - bridge: vmbr_bgp
    fixed_pools:
      - 10.66.100.0/24
      - 10.66.102.0/23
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
```

Multiple fixed pools can be mixed on the same bridge via `fixed_pools` (the legacy single `fixed_pool` is also accepted). Each pool automatically excludes its network and broadcast addresses. Any guest default next hop, if needed, is configured separately by the deployment.

Defaults applied automatically:

- `mode`: `dry-run`
- `proxmox`: local endpoint `https://127.0.0.1:8006`, token `/etc/pve-routed/api-token`, CA `/etc/pve/pve-root-ca.pem`, node `auto`
- `events`: TAP pattern, `qemu_source: auto`, 20ms debounce, queue 4096, API concurrency 8
- `reconcile`: inventory 10s, transition 100ms/5s/1s, full 30s, cache TTL 10s, retry 1s/30s
- `frr`: `/usr/bin/vtysh`, timeout 3s, static tag 42000
- `metrics`: `127.0.0.1:9810` (set `listen: off` to disable)
- `source_guard`: disabled, `/usr/sbin/nft`, timeout 3s
- `excluded_addresses`: network and broadcast addresses are excluded automatically
- `source_accept_ranges`: defaults to all `fixed_pools` plus `bgp.vip_pool`
- `bgp_peers[].maximum_prefix`: defaults to the number of allowed prefixes

See [examples/config.yaml](examples/config.yaml) for the annotated example.

## CLI

```text
pve-routedctl validate|preflight|phase0|discover|diff|snapshot|vm list|route list|peer list|explain|reconcile|withdraw|watch-links|source-guard|version
```

Notable operations:

- `withdraw -apply`: explicitly remove managed FRR objects (and source-guard table when enabled).
- `snapshot list|clear`: inspect or clear shared applied-IP snapshots.
- `watch-links`: inspect rtnetlink TAP events.
- `source-guard`: render or apply/cleanup the nftables source guard.

## PVE SDN and QMP Notes

- PVE SDN apply rewrites `/etc/network/interfaces.d/sdn` and runs `ifreload -a`. Define `vmbr_bgp` in a separate sourced file under `/etc/network/interfaces.d/`, never in `sdn`.
- If PVE SDN manages FRR, keep the Ansible-managed base FRR config in `/etc/frr/frr.conf.local`. Otherwise `/etc/frr/frr.conf` may be used.
- On PVE 9.3.1, the main QMP socket is not shared with PVE management. `events.qemu_source: auto` with empty `events.qmp_socket` uses pidfd.

## Verification and Testing

```bash
go test ./...
go vet ./...
go test -race ./...
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./...
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build ./...
```

Reproducible isolated checks are in `scripts/`:

- `phase0-frr-isolated.sh`
- `phase0-ebgp-isolated.sh`
- `phase0-bgp-unnumbered-isolated.sh`
- `phase0-ifupdown2-isolated.sh`
- `phase0-vrrp-isolated.sh`
- `phase0-end-to-end-isolated.sh`
- `phase0-daemon-isolated.sh`
- `phase0-linkwatcher-isolated.sh`
- `phase0-sourceguard-isolated.sh`

## Release Packages

Publishing a GitHub Release triggers `.github/workflows/release.yml`, which builds Linux `amd64` and `arm64` `.deb` packages and attaches them with `SHA256SUMS` to the release.

## License

Apache License 2.0. See [LICENSE](LICENSE).
