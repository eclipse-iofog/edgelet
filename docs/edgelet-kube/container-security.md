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
