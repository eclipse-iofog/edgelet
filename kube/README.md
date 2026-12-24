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
