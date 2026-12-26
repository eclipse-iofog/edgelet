# edgelet-kube

`kube/` is the module [`github.com/eclipse-iofog/edgelet-kube`](go.mod). It builds **edgelet-kube**, a single-node Kubernetes distribution for a branch or site server.

This tree is still in development and is not published.

edgelet-kube is not the edgelet agent. It has its own binary, its own data directory, and its own service. It does not replace `edgelet`, and it does not speak the controller protocol.

## Install

`scripts/install.sh` installs a binary you built and starts it. It works with systemd, OpenRC, SysV init, BusyBox init, runit, and s6.

```sh
sudo sh scripts/install.sh --bin-path=build/edgelet-kube
sudo edgelet-kube-uninstall.sh                 # keeps the cluster data
sudo edgelet-kube-uninstall.sh --remove-data   # deletes it, volumes included
```

A second install is an upgrade. Pods keep running through it. The installer first saves the cluster and the old binary in `/var/lib/edgelet-kube/backup`. If that fails, nothing is changed. `--no-backup` skips it.

```sh
sudo sh scripts/install.sh --rollback          # goes back to before the last upgrade
```

A rollback restores the binary and the cluster together, because an older version may not read newer data. Changes to the cluster since the upgrade are lost, and all pods restart. Volumes stay as they are. An external datastore is not restored: stop the service and put it back to the time of the upgrade with its own tools first, or the old version may not read it.

`--remove-data` keeps paths that the settings move out of `/var/lib/edgelet-kube`, such as `data-dir`, and names them.

| | Log | Pods at a host shutdown |
| --- | --- | --- |
| systemd | journal | stopped by systemd |
| OpenRC, SysV init, BusyBox init, runit | `/var/log/edgelet-kube.log`, five files of 10 MiB | get their grace period, 60 seconds at most |
| s6 | the same file | killed. Run `edgelet-kube stop-pods` after stopping the service to stop them cleanly |

With another init system, let it run `edgelet-kube server` as root, signal only that process, and give it 40 seconds to stop.

## Backup and restore

```sh
sudo edgelet-kube backup /mnt/usb/site-1.backup     # while the server runs
sudo systemctl stop edgelet-kube                    # restore needs a stopped server
sudo edgelet-kube restore /mnt/usb/site-1.backup
sudo systemctl start edgelet-kube
```

- The backup has the cluster database, the certificates and keys, the encryption key of the Secrets, and the settings in `/etc/edgelet-kube`. **Anyone who has the file controls the cluster.** It is readable by root only. Keep copies in a safe place.
- Volumes, images, and an external datastore are not in it. Back them up with their own tools.
- `restore` checks the whole file before it changes anything. Then it stops the pods and puts the backup in place, the settings included. What was there before stays beside it with the ending `.before-restore`, until the next restore.
- After a restore that was interrupted, the next start of the server finishes it.
- A backup also works on another host, with the same or a newer version of edgelet-kube. Install with `--no-start` and restore. If `node-ip` or `advertise-address` is set, change it in the restored settings. Then start. Do not run both hosts at the same time.
- A node keeps the name of its first start, also after a new host name or on another host. A `node-name` that differs from it is an error.

## NetworkPolicy

The server enforces `NetworkPolicy` objects. The rules are in the kernel (iptables and ipset), so they stay active while the server is stopped or upgraded. `disable-network-policy: true` turns this off, and the next start removes the rules.

- A new pod can open connections for a short time, until its address is known. A connection that is already open stays open when a policy changes.
- The node itself always reaches its pods, for example for health checks.
- The pod network is IPv4 only. IPv6 traffic from and to pods is dropped, because it would pass around the policies. For this, the server sets the sysctl `net.bridge.bridge-nf-call-ip6tables` on hosts with IPv6. With `protect-kernel-defaults`, set it yourself.
- If the kernel has no ipset support, pods run, but policies have no effect. The server logs an error at the start, and the installer warns.

## How containers are confined

| | Default | Setting |
| --- | --- | --- |
| seccomp | containers that name no profile get the default filter of containerd | `seccomp-default: false` turns it off |
| AppArmor | the default profile of containerd, where the host has AppArmor and `apparmor_parser` | |
| SELinux | every pod gets a label of its own, where the host has SELinux and our policy | `selinux: false` turns it off |

Privileged containers get none of this. The server logs what is on, and warns when something is missing.

SELinux needs the package `container-selinux`. The install script installs it, and then loads a small policy module of our own. Without the module the server does not start on a host that enforces SELinux. On a permissive host it starts and warns.

```sh
sudo edgelet-kube selinux status
sudo edgelet-kube selinux install   # again after a change of data-dir or default-local-storage-path
```

The data directory and the storage directory can't be behind a symbolic link on such a host. Use the real path in the settings, or a bind mount.

A directory of the host that a pod mounts with `hostPath` needs a container label:

```sh
sudo semanage fcontext -a -t container_file_t '/srv/app(/.*)?'
sudo restorecon -R /srv/app
```
