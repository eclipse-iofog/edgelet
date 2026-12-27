# edgelet-kube

[![CI](https://github.com/eclipse-iofog/edgelet/actions/workflows/ci-kube.yml/badge.svg)](https://github.com/eclipse-iofog/edgelet/actions/workflows/ci-kube.yml)
[![License](https://img.shields.io/badge/license-EPL--2.0-blue)](../LICENSE)

**Kubernetes for one server at a branch or site.**

edgelet-kube is a single-node Kubernetes distribution. One binary has the control plane, containerd, crun, the network plugins and the add-ons. By default, the cluster state is in a SQLite database on the same host.

> [!NOTE]
> edgelet-kube is in development and has no release yet. For now, [build it from source](#build-from-source).

It is a separate product from [Edgelet](../README.md), the node agent for Eclipse ioFog and Datasance PoT. It has its own binary, service and data directory, and it does not connect to a Controller.

## Why edgelet-kube

- **Made for one node.** A small placement controller replaces the Kubernetes scheduler. Your manifests, Helm charts and `kubectl` work as usual.
- **Pods outlive the server process.** They keep running while edgelet-kube restarts or is upgraded.
- **Upgrades you can undo.** The installer saves the cluster and the old binary first. `--rollback` brings both back.
- **Backup in one command.** `edgelet-kube backup` saves the cluster while it runs, and the file also restores on another host.
- **Works without internet.** Install from a binary and an image archive.
- **Not only systemd.** Also OpenRC, SysV init, BusyBox init, runit and s6.
- **Confined by default.** Containers run with a seccomp filter, with AppArmor or SELinux where the host has it, and `NetworkPolicy` is enforced.

## Requirements

| | |
| --- | --- |
| System | Linux on amd64, arm64, armv7 or riscv64, with cgroup v2 |
| Access | root |
| Free ports | TCP 6443 and 10250. Traefik also uses 80 and 443 |
| Swap | can be on. Containers do not use it |
| Not on the same host | another Kubernetes |

If cgroup v2 is not mounted on a host with OpenRC, such as Alpine, set `rc_cgroup_mode="unified"` in `/etc/rc.conf` and reboot. SELinux hosts need the package `container-selinux`. The installer adds it, but on a host without internet you have to install it first.

With swap on, a Linux kernel older than 6.4 can write mounted Secrets and other volumes in memory to the swap device. If that matters to you, turn swap off or encrypt it.

The kernel needs the module `br_netfilter`. AlmaLinux 10 and other systems based on RHEL 10 have it in the package `kernel-modules-extra`, which cloud images can lack. Install the version of the running kernel with `sudo dnf install kernel-modules-extra-$(uname -r)`. The installer checks this before it changes anything.

## Quick start

Run the commands from the directory `kube/`, with the binary that you built. The script starts the service and waits until the node is ready:

```sh
sudo sh scripts/install.sh --bin-path=build/edgelet-kube
sudo edgelet-kube kubectl get nodes
```

Run a first workload:

```sh
sudo edgelet-kube kubectl create deployment web --image=nginx
sudo edgelet-kube kubectl rollout status deployment web
sudo edgelet-kube kubectl expose deployment web --port=80 --type=NodePort
sudo edgelet-kube kubectl get service web
```

The second command waits until the pod is ready. On a new node this can take a minute or more, because the images of the add-ons are downloaded at the same time. Then open `http://<host address>:<port>` with the port from the last command.

To use `kubectl` on another computer, copy `/etc/edgelet-kube/edgelet-kube.yaml` there and replace `127.0.0.1` with the address of the host. This file gives full control of the cluster, so keep it private.

## What is included

| Add-on | Purpose |
| --- | --- |
| `coredns` | DNS for Services and pods |
| `local-storage` | Volumes on the disk of the host |
| `servicelb` | Gives `LoadBalancer` Services the address of the node |
| `traefik` | Ingress on ports 80 and 443 |
| `cert-manager` | Certificates |
| `metrics-server` | `kubectl top` and autoscaling |
| `gateway-api-crd` | The Gateway API resource types |
| `runtimes` | A RuntimeClass for each container runtime on the host |

All are on by default. Name the ones you don't need under `disable`.

`LoadBalancer` Services, and so Ingress, answer on the address of the node. They don't answer on `127.0.0.1` of the host.

## Configure

Settings are in `/etc/edgelet-kube/config.yaml`. The file is optional. Restart the service after a change.

```yaml
node-name: branch-014
tls-san:
  - k8s.branch-014.example.com
disable:
  - traefik
  - cert-manager
```

Each key is also an option of `edgelet-kube server` and an environment variable, such as `EDGELET_KUBE_NODE_NAME`. Set the node name, the networks, `secrets-encryption` and `data-dir` before the first start. They can't be changed later.

## Operate

| Task | Command |
| --- | --- |
| Upgrade | `sudo sh scripts/install.sh --bin-path=<new binary>` |
| Undo the last upgrade | `sudo sh scripts/install.sh --rollback` |
| Back up a running cluster | `sudo edgelet-kube backup <file>` |
| Restore, with the service stopped | `sudo edgelet-kube restore <file>` |
| Look at containers | `sudo edgelet-kube crictl ps` |
| Stop all pods, with the service stopped | `sudo edgelet-kube stop-pods` |
| Uninstall, keep the data | `sudo edgelet-kube-uninstall.sh` |
| Uninstall, delete the data and volumes | `sudo edgelet-kube-uninstall.sh --remove-data` |

- A rollback discards all changes to the cluster since the upgrade, and all pods restart.
- A backup holds the keys of the cluster, so keep it safe. It does not include volumes, images or an external database.

## Documentation

- [Install, upgrade, roll back and remove](../docs/edgelet-kube/installation.md), with the log and the shutdown behaviour of each init system
- [Back up and restore](../docs/edgelet-kube/backup.md)
- [Network policies](../docs/edgelet-kube/network-policy.md)
- [Container security](../docs/edgelet-kube/container-security.md): seccomp, AppArmor and SELinux

## Limits

- **One node.** You can't add a second one. If the host is down, the cluster is down.
- **Volumes are local.** They are on the disk of the host and are not replicated. The requested size is not enforced.
- **IPv4 only.** IPv6 traffic from and to pods is dropped.
- **Simple placement.** Requests, node selectors, node affinity, taints and host ports count. Pod affinity, anti-affinity and topology spread are ignored, and a pod with a higher priority does not push out another one.

## Build from source

Run these from the root of the repository. On a Debian or Ubuntu host, the first command installs the C toolchain with `apt`. You also need the Go version in [`go.mod`](go.mod).

```sh
sudo TARGETARCH=amd64 ./scripts/install-embed-build-deps
ARCH=amd64 bash kube/scripts/build.sh
```

For an arm64 host, use `arm64` in both lines. On macOS you only need Docker, and one command:

```sh
bash kube/scripts/build.sh --arch=arm64
```

The result is `kube/build/edgelet-kube`.

## Help and contributing

- Report a problem in the [issues](https://github.com/eclipse-iofog/edgelet/issues). Add the output of `edgelet-kube kubectl version`, the Linux distribution and the init system.
- Report a security problem as described in [SECURITY.md](../SECURITY.md), not in an issue.
- See [CONTRIBUTING.md](../CONTRIBUTING.md) before you open a pull request.
- [SBOM.md](SBOM.md) lists the components of edgelet-kube, and [LICENSE-3RD-PARTY.md](LICENSE-3RD-PARTY.md) has their licenses.

## License

[EPL-2.0](../LICENSE)
