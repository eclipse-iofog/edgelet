---
title: Install edgelet-kube
description: "Install, upgrade, roll back and remove edgelet-kube, and see where its log is and how pods stop with each init system."
audience: operator
---

# Install edgelet-kube

This page is for operators who run edgelet-kube on a host. To build the binary first, see [Build from source](../../kube/README.md#build-from-source).

## Install

The install script checks the host, installs the binary and the service, and waits until the node is Ready. It works with systemd, OpenRC, SysV init, BusyBox init, runit, and s6. From the root of the repository, with a binary you built:

```bash
sudo sh kube/scripts/install.sh --bin-path=kube/build/edgelet-kube
```

On a host without internet, add the image archive of the same version with `--images=<file>`. The archive has the images of edgelet-kube and its add-ons, but no packages of the distribution. If the host runs SELinux, install the package `container-selinux` before you run the script.

If the script stops because the kernel module `br_netfilter` is missing, install the package that has it for the running kernel. On AlmaLinux 10 and other systems based on RHEL 10:

```bash
sudo dnf install kernel-modules-extra-$(uname -r)
```

If that version is no longer available, update the kernel, reboot, and install the package for the new one.

## Upgrade and roll back

A second install is an upgrade. Pods keep running through it. The installer first saves the cluster and the old binary in `/var/lib/edgelet-kube/backup`. If that fails, nothing is changed. `--no-backup` skips it.

```bash
sudo sh kube/scripts/install.sh --rollback          # goes back to before the last upgrade
```

A rollback restores the binary and the cluster together, because an older version may not read newer data. Changes to the cluster since the upgrade are lost, and all pods restart. Volumes stay as they are. An external datastore is not restored. Before a rollback, stop the service and put the datastore back to the time of the upgrade with its own tools. Otherwise the old version may not read it.

## Remove edgelet-kube

```bash
sudo edgelet-kube-uninstall.sh                 # keeps the cluster data
sudo edgelet-kube-uninstall.sh --remove-data   # deletes it, volumes included
```

`--remove-data` keeps paths that the settings move out of `/var/lib/edgelet-kube`, such as `data-dir`, and names them.

## Logs and host shutdown

Where the log goes, and what happens to pods when the host shuts down, depends on the init system:

| Init system | Log | Pods at a host shutdown |
| --- | --- | --- |
| systemd | journal | stopped by systemd |
| OpenRC, SysV init, BusyBox init, runit | `/var/log/edgelet-kube.log`, five files of 10 MiB | get their grace period, 60 seconds at most |
| s6 | the same file | killed. Run `edgelet-kube stop-pods` after stopping the service to stop them cleanly |

With another init system, let it run `edgelet-kube server` as root, signal only that process, and give it 40 seconds to stop.
