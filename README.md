# pve-routed

A per-node daemon and management CLI for advertising fixed IPv4 `/32` addresses of QEMU VMs on Proxmox VE into an L3-only fabric from the host's FRR. See [docs/design.md](docs/design.md) for the design.

## Current Implementation Scope

- Strict configuration loading and validation (unknown keys, duplicate keys, overlapping pools, reserved IPs, `source_accept_ranges`, BGP peer authorization)
- Read-only Proxmox API client
- Parsing of `netN`, `ipconfigN`, `tags`, and `cicustom`, with reasons for excluded NICs
- Fixed IP ownership evaluation (first-wins duplicates on the same bridge; existing owners are not preempted)
- Generation and diff planning of desired FRR dynamic configuration (`static route`, `network`, prefix-list, route-map, neighbor)
- VM source IPv4 allow ranges (`source_accept_ranges`) and nftables rule rendering
- Atomic persistence of local ownership records
- `pve-routedctl validate|discover|diff|version`

Not yet implemented (next steps):

- Event monitoring and queues for rtnetlink, QMP, and pidfd
- Applying changes via `vtysh` and read-back verification of FIB and advertisements
- Shared snapshot of applied IPs for running VMs
- Writes in active mode (currently only `mode: dry-run` can start)
- systemd unit, deb package, Ansible integration, and metrics output

## Development Safety Constraints

The development environment consists of live nodes 172.20.4.178–185. Do not perform operations that reboot nodes, disconnect the network, or affect running VMs. At this stage, only read-only checks and dry-run are performed.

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
