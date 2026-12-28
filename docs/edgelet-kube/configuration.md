---
title: Edgelet Kube configuration
description: "Every Edgelet Kube configuration key with its default, where the server reads settings, private registries and external databases."
audience: operator
---

# Edgelet Kube configuration

This page lists the settings of the Edgelet Kube server. It is for operators.

The settings are in `/etc/edgelet-kube/config.yaml`. The file is optional. Restart the service after a change.

```yaml
node-name: branch-014
tls-san:
  - k8s.branch-014.example.com
disable:
  - traefik
secrets-encryption: true
```

## Where the server reads settings

The server reads four sources. A later one replaces an earlier one:

1. The file `/etc/edgelet-kube/config.yaml`
2. The files `/etc/edgelet-kube/config.yaml.d/*.yaml`, in the order of their names
3. Environment variables: `EDGELET_KUBE_` and the key in capitals with underscores, such as `EDGELET_KUBE_NODE_NAME`
4. Options of `edgelet-kube server`, such as `--node-name=branch-014`

In a file, `key+` adds to a list instead of replacing it, such as `disable+`. Write `true`, `false` and numbers without quotes. An unknown key or a wrong type stops the server with a message that names the key.

To use another file, start the server with the option `--config` or set `EDGELET_KUBE_CONFIG_FILE`.

## Settings fixed at the first start

Set these before the first start. Don't change them later:

- `data-dir`
- `node-name`
- `cluster-cidr`, `service-cidr`, `cluster-dns` and `cluster-domain`
- `secrets-encryption`
- `datastore-endpoint`

The node keeps the name of its first start, even if the host gets another name. A `node-name` that differs from it is an error.

## Node and API

| Key | Default | Meaning |
| --- | --- | --- |
| `node-name` | Host name | Name of the node |
| `node-ip` | `advertise-address` if set, else the address of the host name, else that of the default route | Address of the node |
| `node-external-ip` | None | Outside address shown on the node |
| `node-label`, `node-taint` | None | Labels and taints of the node |
| `bind-address` | `0.0.0.0` | Address the API listens on |
| `https-listen-port` | `6443` | Port of the API |
| `advertise-address`, `advertise-port` | Node address, API port | Address and port that the API gives to pods |
| `tls-san` | None | More names and addresses for the API certificate |
| `tls-san-security` | `true` | `false` also adds all addresses of the host to the API certificate |
| `write-kubeconfig` | `/etc/edgelet-kube/edgelet-kube.yaml` | Where the admin kubeconfig goes |
| `write-kubeconfig-mode`, `write-kubeconfig-group` | `0600`, none | File mode and group of the admin kubeconfig |

## Network

| Key | Default | Meaning |
| --- | --- | --- |
| `cluster-cidr` | `10.42.0.0/16` | Pod network. The node uses the first /24. |
| `service-cidr` | `10.43.0.0/16` | Service network |
| `cluster-dns` | 10th address of the Service network | Address of the cluster DNS |
| `cluster-domain` | `cluster.local` | DNS domain of the cluster |
| `service-node-port-range` | `30000-32767` | Ports for NodePort Services |
| `resolv-conf` | File of the host | DNS settings that pods get |
| `disable-network-policy` | `false` | `true` turns off [network policies](network-policy.md) |

## Add-on settings

| Key | Default | Meaning |
| --- | --- | --- |
| `disable` | None | [Add-ons](add-ons.md) to leave out |
| `disable-helm-controller` | `false` | `true` turns off the Helm controller |
| `cluster-issuer-email` | None | Email address for Let's Encrypt |

## Storage and data

| Key | Default | Meaning |
| --- | --- | --- |
| `data-dir` | `/var/lib/edgelet-kube` | See [Data directory](#data-directory) |
| `default-local-storage-path` | `/var/lib/edgelet-kube/storage` | Directory for volumes that are created from then on |
| `datastore-endpoint` | SQLite in the data directory | [External database](#external-database) |
| `datastore-cafile`, `datastore-certfile`, `datastore-keyfile`, `datastore-nats-creds` | None | Certificates and credentials for the external database |

### Data directory

`data-dir` moves the cluster database, the certificates and keys, and the data of the kubelet. These paths stay where they are:

- Images and containers, in `/var/lib/edgelet-kube/agent/containerd`
- Image archives, in `/var/lib/edgelet-kube/agent/images`
- Volumes, in the directory of `default-local-storage-path`

Images take the most space on many nodes. To put everything on another disk, mount the disk at `/var/lib/edgelet-kube` instead of changing `data-dir`.

## Security

| Key | Default | Meaning |
| --- | --- | --- |
| `secrets-encryption` | `false` | `true` [encrypts Secrets](access.md#encrypt-secrets) in the database |
| `seccomp-default` | `true` | Default seccomp filter for containers. See [Edgelet Kube container security](container-security.md). |
| `selinux` | On if the host has SELinux | SELinux labels for pods. `true` is an error on a host without SELinux. |
| `protect-kernel-defaults` | `false` | `true` leaves [kernel modules and settings](installation.md#kernel-settings) alone |

## Images and containers

| Key | Default | Meaning |
| --- | --- | --- |
| `private-registry` | `/etc/edgelet-kube/registries.yaml` | File with [registry mirrors and logins](#private-registries) |
| `system-default-registry` | None | Registry for the add-on images |
| `disable-default-registry-endpoint` | `false` | `true` uses only the mirrors, never the original registry |
| `pause-image` | `docker.io/portainer/pause:latest` | Image of the pod sandbox |
| `snapshotter` | `overlayfs` | Storage driver of containerd |
| `prefer-bundled-bin` | `true` | Uses the bundled tools before those of the host |

### Private registries

Put mirrors and logins in `/etc/edgelet-kube/registries.yaml`, readable by root only:

```yaml
mirrors:
  docker.io:
    endpoint:
      - https://registry.example.com
configs:
  registry.example.com:
    auth:
      username: site
      password: REGISTRY_PASSWORD
    tls:
      ca_file: /etc/ssl/certs/example-ca.pem
```

Replace `REGISTRY_PASSWORD` with the password of the account. Restart the service after a change.

### External database

The cluster uses SQLite. To use another database, set `datastore-endpoint` before the first start. The server accepts the endpoints of [kine](https://github.com/k3s-io/kine), among them `nats://`.

`edgelet-kube backup` then saves only the keys and the settings. Back up the database with its own tools.

## Component options and logs

| Key | Default | Meaning |
| --- | --- | --- |
| `kube-apiserver-arg`, `kube-controller-manager-arg`, `kubelet-arg`, `kube-proxy-arg`, `helm-controller-arg` | None | Extra options for one component, such as `max-pods=50` |
| `debug`, `v`, `vmodule` | Off | More detail in the log |
| `log`, `alsologtostderr` | None, `false` | Log to a file, and to the console as well |
