# Ansible role

`roles/pve_routed` installs the package, places `/etc/pve-routed/config.yaml`,
and optionally manages the persistent bridge, the SDN-safe
`/etc/frr/frr.conf.local` base config, and host sysctls.

The playbook does not reboot nodes or reload networking. FRR reload and
`ifreload` must be planned in a maintenance window.

Key variables (see `roles/pve_routed/defaults/main.yml`):

- `pve_routed_deb`: path to the built `.deb`
- `pve_routed_config_src`: local config file to copy
- `pve_routed_manage_bridge`: write `/etc/network/interfaces.d/pve-routed-<bridge>`
- `pve_routed_manage_frr_local`: write the FRR base config
- `pve_routed_frr_config_path`: target path, default `/etc/frr/frr.conf.local` (SDN-safe); use `/etc/frr/frr.conf` only when PVE SDN FRR is not managing FRR
- `pve_routed_manage_sysctl`: write `/etc/sysctl.d/90-pve-routed.conf`
- `pve_routed_start_service`: enable and start `pve-routed`
- `pve_routed_reload_frr`: allow the FRR reload handler (default false)
- `pve_routed_frr_extra_config`: environment-specific leaf/BGP configuration

Before enabling `pve_routed_manage_bridge`:

- Confirm `/etc/network/interfaces` has `source /etc/network/interfaces.d/*`.
- Do not define `vmbr_bgp` in `/etc/network/interfaces.d/sdn`; PVE SDN rewrites
  that file.
- If PVE SDN manages FRR, keep the Ansible-managed base FRR configuration in
  `/etc/frr/frr.conf.local`.
- Run `pve-routedctl preflight` on each node.
- Start with `mode: dry-run` and review `pve-routedctl discover` / `diff`.

Reloading networking or FRR on a live node can interrupt running VMs. Verify
`ifreload` behavior in a test environment first.
