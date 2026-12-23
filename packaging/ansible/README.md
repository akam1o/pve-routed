# Ansible role

`roles/pve_routed` installs the package (when `pve_routed_deb` is set), writes
`/etc/pve-routed/config.yaml`, and optionally manages the persistent bridge,
FRR base config, and host sysctls.

The role can render a minimal config from variables when
`pve_routed_config_src` is empty. At minimum set `pve_routed_frr_asn` and
`pve_routed_fixed_pools` (or `pve_routed_config_src`). Example:

```yaml
- hosts: pve_nodes
  become: true
  roles:
    - role: pve_routed
      vars:
        pve_routed_deb: /tmp/pve-routed_0.1.0_amd64.deb
        pve_routed_frr_asn: 65101
        pve_routed_fixed_pools:
          - 10.66.100.0/24
          - 10.66.102.0/23
        pve_routed_manage_bridge: true
```

Key variables (see `roles/pve_routed/defaults/main.yml`):

- `pve_routed_deb`: path to the built `.deb`; empty skips package installation
- `pve_routed_config_src`: local config file to copy; empty renders `config.yaml.j2`
- `pve_routed_mode`: `dry-run` or `active`
- `pve_routed_bridge`: bridge name, default `vmbr_bgp`
- `pve_routed_frr_update_source`: optional BGP `update-source` for the VM peer group; set separately when needed
- `pve_routed_fixed_pools`: list of fixed pools on the bridge (multiple `/24`, `/23`, etc.)
- `pve_routed_bgp_enabled`, `pve_routed_bgp_*`, `pve_routed_bgp_peers`: BGP config for generated config
- `pve_routed_bgp_unnumbered_interfaces`: leaf-facing interfaces configured as BGP unnumbered (`neighbor <iface> interface remote-as external`)
- `pve_routed_bgp_leaf_route_map_out`: optional outbound route-map for BGP unnumbered leaf neighbors
- `pve_routed_manage_bridge`: write `/etc/network/interfaces.d/pve-routed-<bridge>`
- `pve_routed_manage_frr_local`: write the FRR base config
- `pve_routed_frr_config_path`: target path, default `/etc/frr/frr.conf.local` (SDN-safe); use `/etc/frr/frr.conf` only when PVE SDN FRR is not managing FRR
- `pve_routed_manage_sysctl`: write `/etc/sysctl.d/90-pve-routed.conf` (includes `net.ipv4.ip_forward=1` and per-bridge `forwarding=1`, `send_redirects=0`, `rp_filter`)
- `pve_routed_start_service`: enable and start `pve-routed`
- `pve_routed_reload_frr`: allow the FRR reload handler (default false)
- `pve_routed_frr_extra_config`: environment-specific leaf/BGP configuration

The playbook does not reboot nodes or reload networking. FRR reload and
`ifreload` must be planned in a maintenance window.

Before enabling `pve_routed_manage_bridge`:

- Confirm `/etc/network/interfaces` has `source /etc/network/interfaces.d/*`.
- Do not define `vmbr_bgp` in `/etc/network/interfaces.d/sdn`; PVE SDN rewrites
  that file.
- If PVE SDN manages FRR, keep the Ansible-managed base FRR configuration in
  `/etc/frr/frr.conf.local`.
- Run `pve-routedctl preflight` on each node.
- Start with `mode: dry-run` and review `pve-routedctl discover` / `diff`.
