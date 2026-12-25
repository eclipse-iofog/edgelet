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

A second install is an upgrade. Pods keep running through it.

`--remove-data` keeps paths that the settings move out of `/var/lib/edgelet-kube`, such as `data-dir`, and names them.

| | Log | Pods at a host shutdown |
| --- | --- | --- |
| systemd | journal | stopped by systemd |
| OpenRC, SysV init, BusyBox init, runit | `/var/log/edgelet-kube.log`, five files of 10 MiB | get their grace period, 60 seconds at most |
| s6 | the same file | killed. Run `edgelet-kube stop-pods` after stopping the service to stop them cleanly |

With another init system, let it run `edgelet-kube server` as root, signal only that process, and give it 40 seconds to stop.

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
