# Operations Guide

## Supported Proxmox Versions

- Proxmox VE 9.x, based on Debian 13 (`trixie`). Verified on PVE 9.3.1 / Debian 13.8 / FRR 10.6.1.
- Proxmox VE 8.x / Debian 12 (`bookworm`) is not supported.

## Safety Rules

- Do not restart Proxmox nodes or reload networking/FRR on live nodes without a maintenance window.
- pve-routed does not withdraw routes when the service stops. This avoids an outage on restart, but it also means stale routes can remain if the daemon stays down.
- Use `mode: dry-run` first and review `pve-routedctl discover` and `pve-routedctl diff`.

## PVE SDN Coexistence

- PVE SDN apply rewrites `/etc/network/interfaces.d/sdn` and runs `ifreload -a`.
- Define `vmbr_bgp` in `/etc/network/interfaces` or another sourced file under `/etc/network/interfaces.d/`, never in `sdn`.
- Keep `source /etc/network/interfaces.d/*` in `/etc/network/interfaces`.
- Do not create the bridge only with `ip link`.
- If PVE SDN manages FRR, keep the Ansible-managed base FRR configuration in `/etc/frr/frr.conf.local`. PVE SDN merges it into `/etc/frr/frr.conf` and reloads FRR. pve-routed re-applies its dynamic config on the next reconcile.

Run preflight on each node:

```bash
pve-routedctl preflight -config /etc/pve-routed/config.yaml
pve-routedctl phase0 -config /etc/pve-routed/config.yaml
```

## PVE API Token

Create a read-only token and grant `PVEAuditor` to the user with token privilege separation disabled, then place the token secret in `/etc/pve-routed/api-token` (mode `0600`):

```bash
pveum user add pve-routed@pve
pveum acl modify / --users pve-routed@pve --roles PVEAuditor
pveum user token add pve-routed@pve node0001 --privsep 0
install -m 0600 /dev/null /etc/pve-routed/api-token
```

`pve-routedctl discover` returns `vms=0` or `complete=false` with permission errors when the token cannot read VM config/status. Verify that `/cluster/resources?type=vm` and `/nodes/<node>/qemu/<vmid>/config?current=1` succeed with the token.

## Guest Default Next Hop

`pve-routed` does not model a subnet or gateway. If guests need a default route on the isolated bridge, configure a deployment-specific next-hop address on the bridge (for example `10.66.100.1/32`) and add it to `networks[].excluded_addresses` so it is not treated as a VM address, then set `gw` in the VM `ipconfigN`. Ensure `net.ipv4.conf.<bridge>.forwarding=1` is set explicitly so return traffic from guests is forwarded.

## Isolated FRR Check

On a test node where `frr.service` is inactive, run the isolated Phase 0 check. It uses a private mount and network namespace and does not modify the host `/etc/frr`, `/run/frr`, or network:

```bash
sudo scripts/phase0-frr-isolated.sh
sudo scripts/phase0-ebgp-isolated.sh
sudo scripts/phase0-bgp-unnumbered-isolated.sh
sudo scripts/phase0-ifupdown2-isolated.sh
sudo scripts/phase0-vrrp-isolated.sh
sudo PVE_ROUTED_BIN=/path/to/pve-routed scripts/phase0-end-to-end-isolated.sh
sudo PVE_ROUTED_BIN=/path/to/pve-routed scripts/phase0-daemon-isolated.sh
sudo PVE_ROUTED_CTL_BIN=/path/to/pve-routedctl scripts/phase0-linkwatcher-isolated.sh
sudo PVE_ROUTED_CTL_BIN=/path/to/pve-routedctl scripts/phase0-sourceguard-isolated.sh
```

The VRRP script downloads keepalived/libnl to a temporary directory, creates a temporary `/etc/keepalived` config-options file only if needed, and removes it on exit. It requires `apt-get download` network access.

## Rollout

1. Install the package and configuration.
2. Validate configuration: `pve-routedctl validate -config /etc/pve-routed/config.yaml`.
3. Confirm `preflight` and `phase0` are clean.
4. Start in `mode: dry-run`.
5. Review `pve-routedctl vm list`, `route list`, `peer list`, `diff`, and `explain -vmid <id>`.
6. Switch to `mode: active` and start the systemd service.

## Config Reload

Send `SIGHUP` to reload `/etc/pve-routed/config.yaml` without restarting the service:

```bash
systemctl kill -s HUP pve-routed
```

Invalid configuration is rejected and the previous good configuration is kept. In active mode, host preflight is also re-run for the new networks before the reload is accepted. Changes to `mode`, `proxmox.node`, `events`, or `metrics` require a service restart; changes to networks, BGP peers, FRR settings, snapshots, source guard, and reconcile intervals are applied on reload.

## Failure Handling

| Failure | Expected behavior |
|---|---|
| PVE API partial failure | Inventory is marked incomplete; FRR writes are skipped and existing ownership is kept. |
| FRR restart or reload | Dynamic configuration is lost; the next reconcile detects the diff and re-applies it. |
| pve-routed restart | The daemon loads local state and reconciles; it does not withdraw everything on shutdown. |
| Invalid config | The daemon refuses to start; a reload keeps the previous good config. |
| Bridge disappearance / wrong FIB | New advertisement is blocked; operational verification reports the mismatch. |
| Cluster partition / dual execution | New ownership is held; recover after confirming Proxmox HA fencing. |

Check service health and metrics:

```bash
systemctl status pve-routed
curl -s http://127.0.0.1:9810/metrics
journalctl -u pve-routed -f
```

## Manual Withdrawal

`withdraw` removes only objects identified as pve-routed-managed from FRR running-config (tagged static routes, `PVER-*` policies/peers, managed networks). It does not stop the service.

```bash
# Show what would be withdrawn.
pve-routedctl withdraw -config /etc/pve-routed/config.yaml

# Actually withdraw and clear local ownership state.
# If source_guard.enabled is true, the pve_routed nftables table is removed too.
pve-routedctl withdraw -config /etc/pve-routed/config.yaml -apply
```

If shared snapshots were used, inspect or clear them explicitly:

```bash
pve-routedctl snapshot list -config /etc/pve-routed/config.yaml
pve-routedctl snapshot clear -config /etc/pve-routed/config.yaml -vmid 201 -nic 0
```

## QMP and pidfd

On PVE 9.3.1, the main QMP socket `/run/qemu-server/<vmid>.qmp` is shared with PVE management and qmeventd uses a separate `qmp-event` chardev. pve-routed therefore uses pidfd by default (`events.qemu_source: auto` with `events.qmp_socket` empty). Only configure `events.qmp_socket` after verifying an independent QMP path in the target environment.

## Source Guard

`source_accept_ranges` per network defines allowed VM-originated IPv4 sources. Applying the generated nftables table is opt-in:

```yaml
source_guard:
  enabled: true
  timeout: 3s
```

When enabled in active mode, pve-routed atomically rebuilds `table inet pve_routed` with per-TAP source checks. To remove the table explicitly:

```bash
pve-routedctl source-guard -config /etc/pve-routed/config.yaml -cleanup -apply
```

Use `pve-routedctl explain -vmid <id> -read-frr` to compare desired ownership/routes/peers with the current FRR running-config.
