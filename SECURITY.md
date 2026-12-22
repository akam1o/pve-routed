# Security Policy

Please report security issues privately to the maintainer rather than opening a public issue with exploit details.

Include:

- affected version or commit
- deployment details relevant to the issue (Proxmox VE / FRR version, enabled features such as `source_guard`)
- reproduction steps and impact

The project runs as root on Proxmox VE nodes because it needs `vtysh`, rtnetlink, pidfd, and host state access. Protect `/etc/pve-routed/api-token` and configuration files with appropriate permissions. `source_guard` is opt-in and should be evaluated against the trust model of the VM network.
