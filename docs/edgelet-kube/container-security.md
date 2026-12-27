---
title: edgelet-kube container security
description: "How edgelet-kube confines containers with seccomp, AppArmor and SELinux, and what to set up on a host with SELinux."
audience: operator
---

# edgelet-kube container security

This page describes how edgelet-kube confines containers, and what a host with SELinux needs.

## Defaults

| Mechanism | Default | Setting |
| --- | --- | --- |
| seccomp | containers that name no profile get the default filter of containerd | `seccomp-default: false` turns it off |
| AppArmor | the default profile of containerd, where the host has AppArmor and `apparmor_parser` | None |
| SELinux | every pod gets a label of its own, where the host has SELinux and our policy | `selinux: false` turns it off |

Privileged containers get none of this. The server logs what is on, and warns when something is missing.

## SELinux

SELinux needs the package `container-selinux`. The install script installs it, and then loads a small policy module of our own. The image archive does not contain the package, so install it first on a host without internet. Without the module the server does not start on a host that enforces SELinux. On a permissive host it starts and warns.

```bash
sudo edgelet-kube selinux status
sudo edgelet-kube selinux install   # again after a change of data-dir or default-local-storage-path
```

`edgelet-kube restore` sets the labels itself when the policy module is loaded.

The data directory and the storage directory can't be behind a symbolic link on such a host. Use the real path in the settings, or a bind mount.

A directory of the host that a pod mounts with `hostPath` needs a container label:

```bash
sudo semanage fcontext -a -t container_file_t '/srv/app(/.*)?'
sudo restorecon -R /srv/app
```
