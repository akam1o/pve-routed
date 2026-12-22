# Ansible example

This playbook is an example for installing the `pve-routed` package and placing
its configuration on Proxmox VE nodes. It does not restart nodes or reload
networking.

Before enabling `pve_routed_manage_bridge`:

- Confirm `/etc/network/interfaces` has `source /etc/network/interfaces.d/*`.
- Do not define `vmbr_bgp` in `/etc/network/interfaces.d/sdn`; PVE SDN rewrites
  that file.
- If PVE SDN manages FRR, keep the Ansible-managed base FRR configuration in
  `/etc/frr/frr.conf.local`.
- Run `pve-routedctl preflight` on each node.
- Start with `mode: dry-run` and review `pve-routedctl discover` / `diff`.

Reloading networking or FRR on a live node can interrupt running VMs. Plan
maintenance windows or verify `ifreload` behavior in a test environment first.
