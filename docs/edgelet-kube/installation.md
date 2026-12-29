---
title: Install Edgelet Kube
description: "Prepare a Linux host, install Edgelet Kube with or without internet access, upgrade it, roll an upgrade back, and remove it."
audience: operator
---

<!-- docs-lint-disable-file N1: Edgelet Kube releases are published from two repositories; this page names both. -->

# Install Edgelet Kube

This page shows how to prepare a host and how to install, upgrade, roll back and remove Edgelet Kube. It is for operators who run the server.

One script does the work. It checks the host, installs the binary and the service, starts it, and waits up to two minutes until the node is ready.

> **Note:** Edgelet Kube has a release candidate for tests, and no final release yet. For now, [install the release candidate](#install-a-release-candidate). The commands without `--version` need a final release.

## Requirements

You need Linux with cgroup v2, root access and two free ports. The script checks most of this before it changes anything.

| Item | Requirement |
| --- | --- |
| Architecture | amd64, arm64, armv7 or riscv64 |
| Memory | 2 GiB is the size of the test hosts. An idle server used about 510 MiB in a test on arm64 with some add-ons turned off. All add-ons need more, and your own pods come on top. |
| Processor | The test hosts have 2 CPUs. |
| Disk | About 0.4 GiB for the data directory in the same test, before your own images, volumes and backups. |
| cgroups | cgroup v2 at `/sys/fs/cgroup`, with the controllers `cpu`, `cpuset`, `memory` and `pids` |
| Ports | TCP 6443 for the Kubernetes API and TCP 10250 for the kubelet. Traefik also uses 80 and 443 on the node address. |
| Init system | systemd, OpenRC, SysV init, BusyBox init, runit or s6. OpenWrt and Upstart are not supported. |
| Swap | Can be on. Containers do not use it. See [Prepare the host](#prepare-the-host). |
| Other Kubernetes | None on the same host, and no network interface `cni0` left behind by one |

## Prepare the host

Do the steps that apply to your host:

- **OpenRC, such as Alpine:** if cgroup v2 is not mounted at `/sys/fs/cgroup`, set `rc_cgroup_mode="unified"` in `/etc/rc.conf` and reboot.
- **systemd with cgroup v1:** add `systemd.unified_cgroup_hierarchy=1` to the kernel command line and reboot.
- **AppArmor:** install the package `apparmor`. It has the program `apparmor_parser`.
- **SELinux:** the script installs the package `container-selinux`. On a host without internet access, install it first.
- **AlmaLinux 10 and other systems based on RHEL 10:** install the extra kernel modules. The pod network needs the module `br_netfilter` from them, and cloud images can lack it.

  ```bash
  sudo dnf install kernel-modules-extra-$(uname -r)
  ```

  If that version is no longer available, update the kernel, reboot, and install the package for the new one.

- **Swap on, with a kernel older than 6.4:** the kernel can write mounted Secrets and other volumes in memory to the swap device. If that matters to you, turn swap off or encrypt it. To make the server refuse a host with swap, set `fail-swap-on=true` in `kubelet-arg`.

### Kernel settings

The server loads the module `br_netfilter` and turns on these settings:

- `net.ipv4.ip_forward`
- `net.bridge.bridge-nf-call-iptables`
- `net.bridge.bridge-nf-call-ip6tables`, on hosts with IPv6

With `protect-kernel-defaults: true` it changes none of these, and you must set them yourself.

`NetworkPolicy` objects need more kernel modules: `ip_set`, `ip_set_hash_ip`, `ip_set_hash_net`, `xt_set`, `xt_physdev`, `xt_multiport` and `xt_NFLOG`. The script warns if one is missing.

## Choose the fixed settings

You can't change some settings after the first start: the pod and Service networks, the node name, the data directory, the database and the encryption of Secrets. If the defaults don't fit, write `/etc/edgelet-kube/config.yaml` before you install. See [Edgelet Kube configuration](configuration.md).

## Install

### Install with internet access

Download the script of the release and run it. Releases are on the [releases page](https://github.com/eclipse-iofog/edgelet/releases), with tags that start with `edgelet-kube-v`.

```bash
curl -fsSL "https://github.com/eclipse-iofog/edgelet/releases/download/edgelet-kube-v{{EDGELET_KUBE_VERSION}}/edgelet-kube-install.sh" -o edgelet-kube-install.sh
sudo sh edgelet-kube-install.sh
```

The script installs the release with the highest version and checks the download against `SHA256SUMS`. It does not pick release candidates. For one specific release, name its tag:

```bash
sudo sh edgelet-kube-install.sh --version=edgelet-kube-v{{EDGELET_KUBE_VERSION}}
```

Two repositories publish releases from the same code: `eclipse-iofog/edgelet` and `Datasance/edgelet`. The script downloads from the one that published it.

### Install a release candidate

Release candidates are for tests. The script installs one only when you name its tag:

```bash
curl -fsSL "https://github.com/eclipse-iofog/edgelet/releases/download/edgelet-kube-v1.37.2-rc.3%2Bedgelet1/edgelet-kube-install.sh" -o edgelet-kube-install.sh
sudo sh edgelet-kube-install.sh --version=edgelet-kube-v1.37.2-rc.3+edgelet1
```

### Install without internet access

1. On another computer, download these files from the same release:
   - `edgelet-kube-install.sh`
   - `edgelet-kube-linux-ARCH`
   - `edgelet-kube-airgap-images-ARCH.tar.zst`
   - `SHA256SUMS`
2. Compare the files with `SHA256SUMS`, and copy them to the host.
3. Install from the files:

   ```bash
   sudo sh edgelet-kube-install.sh --bin-path=./edgelet-kube-linux-ARCH --images=./edgelet-kube-airgap-images-ARCH.tar.zst
   ```

`ARCH` is `amd64`, `arm64`, `arm` or `riscv64`. Use `arm` for armv7.

The archive has the images of Edgelet Kube and its add-ons, but no packages of the distribution and none of your own images. To add your own, copy an image archive to `/var/lib/edgelet-kube/agent/images`. The server imports it without a restart.

### Install a binary you built

To build the binary, see [Build from source](../../kube/README.md#build-from-source). Then run the script from the root of the repository:

```bash
sudo sh kube/scripts/install.sh --bin-path=kube/build/edgelet-kube
```

### Script options

| Option | Effect |
| --- | --- |
| `--version=TAG` | Installs this release. You can't combine it with `--bin-path`. |
| `--bin-path=FILE` | Installs this binary. Nothing is downloaded. |
| `--images=FILE` | Adds this image archive. |
| `--init=NAME` | Uses this init system: `systemd`, `openrc`, `sysv`, `busybox`, `runit` or `s6`. Default: the one that runs. |
| `--no-start` | Installs only. Use it before a restore on a new host. |
| `--no-backup` | Upgrades without a backup. A rollback is then not possible. |
| `--rollback` | Undoes the last upgrade. You can combine it with `--init` only. |

The script also adds the commands `kubectl`, `ctr` and `crictl`, unless the host already has them.

With another init system, let it run `edgelet-kube server` as root. It must signal only that process and give it 40 seconds to stop.

Continue with [First steps with Edgelet Kube](first-steps.md).

## Upgrade and roll back

### Upgrade

To upgrade, download the script of the new release and run it. Pods keep running, and the API is away for some seconds.

```bash
sudo sh edgelet-kube-install.sh
```

The script first saves the cluster and the old binary in `/var/lib/edgelet-kube/backup`. If that fails, it changes nothing. It keeps only the state before the last upgrade, so [make your own backup](backup.md) as well.

An external database is not saved. Back it up with its own tools before the upgrade.

### Roll back

```bash
sudo sh edgelet-kube-install.sh --rollback
```

The rollback restores the binary and the cluster together, because an older version may not read newer data. It has these effects:

- Changes to the cluster since the upgrade are lost.
- All pods restart.
- Volumes stay as they are, with the data that your workloads wrote since the upgrade.

A rollback works once after each upgrade, and not after an upgrade with `--no-backup`. If the restore fails, the script starts the newer version again and says why.

With an external database, the script restores only the binary, the certificates and the settings, and prints a warning. Before the rollback, stop the service and put the database back to the time of the upgrade. Otherwise the old version may not read it.

## Remove Edgelet Kube

This command stops all pods and removes the program and the service:

```bash
sudo edgelet-kube-uninstall.sh
```

The cluster data and the settings stay, so another install continues with the same cluster. The copy for a rollback is deleted.

To delete the cluster data, the settings and all volumes as well:

```bash
sudo edgelet-kube-uninstall.sh --remove-data
```

The script names and keeps paths that your settings moved elsewhere, such as `data-dir`. If it fails, run it again. It continues where it ended.
