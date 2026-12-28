---
title: Edgelet Kube architecture
description: "The processes Edgelet Kube runs on a host, what happens when you create a workload, what keeps running, and where the files are."
audience: operator
---

# Edgelet Kube architecture

This page describes how Edgelet Kube works on a host. It is for operators who want to know what runs there, what survives a restart, and where the files are.

## Processes on the host

The whole control plane and the node services run in one process, the Edgelet Kube server. containerd is a second process that the server starts and watches. If containerd ends, the server starts it again.

```mermaid
flowchart TB
  client["kubectl and other clients"]

  subgraph host["Host"]
    subgraph server["Edgelet Kube server, one process"]
      api["Kubernetes API<br/>port 6443"]
      cm["Controller manager"]
      own["Own controllers<br/>placement, add-ons, LoadBalancer addresses"]
      kubelet["kubelet"]
      proxy["kube-proxy and network policies"]
      kine["kine"]
    end
    db[("SQLite database")]
    ctr["containerd<br/>second process"]
    rules["Kernel rules<br/>iptables and ipset"]
    pods["Your pods and the add-on pods"]
    vol[("Volumes<br/>directories on the disk")]
  end

  client --> api
  cm --> api
  own --> api
  kubelet --> api
  proxy --> api
  api --> kine
  kine --> db
  kubelet --> ctr
  ctr -->|"crun"| pods
  proxy --> rules
  rules --- pods
  pods --- vol
```

| Part | What it does |
| --- | --- |
| Kubernetes API | Listens on port 6443. All other parts work through it. |
| Controller manager | Keeps Deployments, Jobs and other objects as declared. |
| Own controllers | Place pods on the node, install the add-ons, and give LoadBalancer Services an address. |
| kine | Keeps the cluster data in a database instead of etcd. The default is a SQLite file in the data directory. |
| kubelet | Starts and checks the pods of the node. |
| kube-proxy and network policies | Write the rules for Services and `NetworkPolicy` objects into the kernel, with iptables and ipset. The rules stay when the server is stopped. |
| containerd | Pulls images and starts containers with crun. A small helper process stays with each pod. |

## Create a workload

This happens when you apply a Deployment:

1. `kubectl` sends the object to the Kubernetes API, and kine saves it in the database.
2. The controller manager creates the pods for it.
3. The placement controller checks that each pod fits the node, and assigns it. This replaces the Kubernetes scheduler.
4. The kubelet asks containerd for the containers. containerd pulls the images and starts the containers with crun.
5. kube-proxy and the policy controller write the network rules into the kernel.

## What keeps running

Pods run beside the server process, so they don't stop with it:

| Event | API | Pods |
| --- | --- | --- |
| Service restart or upgrade | Away for some seconds | Keep running |
| Service stopped | Away | Keep running, but nothing restarts a failed container |
| Rollback or restore | Away for a short time | All restart |
| Host restart | Away until the service is up | Start again with the service |

WebAssembly pods are an exception. If their runtime can't hand them to a restarted containerd, their containers restart once.

## Paths on the host

| Path | Content |
| --- | --- |
| `/usr/local/bin/edgelet-kube` | The program, with all bundled tools |
| `/etc/edgelet-kube` | Settings and the admin kubeconfig |
| `/var/lib/edgelet-kube/db` | Cluster database |
| `/var/lib/edgelet-kube/server` | Certificates and keys |
| `/var/lib/edgelet-kube/agent` | Images, containers and kubelet data |
| `/var/lib/edgelet-kube/storage` | Volumes |
| `/var/lib/edgelet-kube/backup` | State before the last upgrade, for a rollback |
| `/var/lib/edgelet-kube/data` | The bundled tools, unpacked at the first start of each version |
| `/run/edgelet-kube` | Runtime state and the containerd socket |

The keys `data-dir` and `default-local-storage-path` move some of these. See [Data directory](configuration.md#data-directory).
