---
title: Edgelet Kube container security
description: "How Edgelet Kube confines containers with seccomp, AppArmor and SELinux, and what to set up on a host with SELinux."
audience: operator
---

# Edgelet Kube container security

This page describes how Edgelet Kube confines containers, and what a host with SELinux needs. It is for operators.

## Defaults

| Mechanism | Default | To change it |
| --- | --- | --- |
| seccomp | Containers that name no profile get the default filter of containerd. | `seccomp-default: false` turns it off |
| AppArmor | Containers get the default profile of containerd, if the host has AppArmor and `apparmor_parser`. | Set a profile in the pod |
| SELinux | Every pod gets a label of its own, if the host has SELinux and the policy module of Edgelet Kube. | `selinux: false` turns it off |

Privileged containers get none of this. The server logs what is on, and warns when something is missing.

If a program fails with `Operation not permitted`, although it works elsewhere, the seccomp filter can be the cause. Give that pod a profile of its own instead of making it privileged.

## `dig` and `nslookup` on Ubuntu 26.04

On Ubuntu 26.04, `dig` and `nslookup` of BIND 9.18 can crash in a container, with `kill: Permission denied` and `Segmentation fault`. Images based on Debian 12 have this version. Ubuntu has AppArmor profiles of its own for `/usr/bin/dig` and `/usr/bin/nslookup`. They also apply in containers, and together with the default profile they stop the signals that these programs send to themselves. DNS in the cluster is not affected.

Change the container, not the host:

- Test DNS with `getent hosts NAME`, or with `nslookup` of a BusyBox or Alpine image.
- Use an image with BIND 9.20, such as one based on Debian 13.

If you can't change the image, you can turn off the two profiles on the host. **`dig` and `nslookup` then run without this protection on the host itself too.** Containers keep the default profile. The change applies at once and stays after a restart of the host.

```bash
sudo ln -s /etc/apparmor.d/dig /etc/apparmor.d/nslookup /etc/apparmor.d/disable/
sudo apparmor_parser -R /etc/apparmor.d/dig /etc/apparmor.d/nslookup
```

To turn them on again:

```bash
sudo rm /etc/apparmor.d/disable/dig /etc/apparmor.d/disable/nslookup
sudo apparmor_parser -r /etc/apparmor.d/dig /etc/apparmor.d/nslookup
```

## SELinux

Edgelet Kube needs the package `container-selinux` and a small policy module of its own. The install script installs the package and loads the module. The image archive does not contain the package, so install it first on a host without internet access.

Without the module, the server does not start on a host that enforces SELinux. On a permissive host it starts and warns.

```bash
sudo edgelet-kube selinux status
sudo edgelet-kube selinux install
```

Run the second command again after you change `data-dir` or `default-local-storage-path`. `edgelet-kube restore` sets the labels itself when the policy module is loaded.

The data directory and the storage directory can't be behind a symbolic link on such a host. Use the real path in the settings, or a bind mount.

### Label a host directory

A directory of the host that a pod mounts with `hostPath` needs a container label:

```bash
sudo semanage fcontext -a -t container_file_t '/srv/app(/.*)?'
sudo restorecon -R /srv/app
```

Replace `/srv/app` with your directory.
