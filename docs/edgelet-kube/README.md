---
title: Edgelet Kube reference
description: "Reference for Edgelet Kube, a single-node Kubernetes distribution: install and run the server, deploy applications on it, and know its limits."
audience: operator
---

# Edgelet Kube reference

Edgelet Kube (`edgelet-kube`) is Kubernetes for one server at a branch or site. One binary contains the control plane, containerd, crun, the network plugins and the add-ons. By default, the cluster data is in a SQLite database on the same host.

These pages are for operators who run the server, and for developers who deploy applications on it. It is a separate product from Edgelet: it has its own binary, service and data directory, and it does not connect to a Controller.

Start with [Install Edgelet Kube](installation.md) to set up a server, or with [Deploy applications on Edgelet Kube](deploy-applications.md) if someone else runs it for you.

> **Note:** Edgelet Kube has a release candidate for tests, and no final release yet. To try it, [install the release candidate](installation.md#install-a-release-candidate).

## Limits

Check these limits before you plan a site:

| Limit | What it means |
| --- | --- |
| One node | You can't add a second server or an agent node. If the host is down, the cluster is down. |
| IPv4 only | Pods and Services have IPv4 addresses, and the host needs one too. IPv6 traffic from and to pods is dropped. |
| Simple pod placement | There is no Kubernetes scheduler. A pod starts if it fits the node. See [What has no effect](deploy-applications.md#what-has-no-effect). |
| Local volumes | The default storage class keeps volumes on the disk of the host. They are not replicated. |
| Fixed network and name | You can't change the pod network, the Service network or the node name of an existing cluster. |
| Linux only | It runs on amd64, arm64, armv7 and riscv64. Tests on nodes cover amd64 and arm64. On riscv64, `metrics-server` and `cert-manager` are not included. |

## Run the server

| Page | What it covers |
| --- | --- |
| [Edgelet Kube architecture](architecture.md) | The processes on the host, what keeps running, the paths |
| [Install Edgelet Kube](installation.md) | Requirements, host setup, install with and without internet access, upgrade, rollback, removal |
| [First steps with Edgelet Kube](first-steps.md) | Check the node, use `kubectl` from another computer, run a first workload |
| [Edgelet Kube configuration](configuration.md) | Every key, private registries, external database |
| [Edgelet Kube add-ons](add-ons.md) | What is included, and how to leave a part out |
| [Operate Edgelet Kube](operations.md) | Restart, logs, host shutdown, containers and images |
| [Back up and restore Edgelet Kube](backup.md) | Save the cluster to one file, restore it on the same or another host |
| [Troubleshoot Edgelet Kube](troubleshooting.md) | Messages of the installer and the server, pods, network, backup |

## Network, storage and security

| Page | What it covers |
| --- | --- |
| [Edgelet Kube networking](networking.md) | Pod and Service networks, ways to reach a workload, firewall |
| [Edgelet Kube network policies](network-policy.md) | How `NetworkPolicy` is enforced, and its limits |
| [Edgelet Kube storage](storage.md) | The storage class `local-path` and where volumes are |
| [Edgelet Kube container security](container-security.md) | seccomp, AppArmor and SELinux |
| [Edgelet Kube access and Secrets](access.md) | The admin file, users with limited rights, encryption of Secrets |

## Deploy applications

| Page | What it covers |
| --- | --- |
| [Deploy applications on Edgelet Kube](deploy-applications.md) | What differs from a larger cluster, Helm charts, updates, runtimes |
| [Expose applications on Edgelet Kube](expose-applications.md) | Services, Ingress, certificates, limits on who can connect |
| [Keep application data on Edgelet Kube](application-data.md) | Volumes, ConfigMaps and Secrets |
| [Troubleshoot applications on Edgelet Kube](troubleshoot-applications.md) | Find out why a pod does not run |

For Kubernetes in general, see the [Kubernetes documentation](https://kubernetes.io/docs/home/).
