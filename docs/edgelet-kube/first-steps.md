---
title: First steps with Edgelet Kube
description: "Check a fresh Edgelet Kube node, use kubectl from another computer, and run a first workload that you can open in a browser."
audience: operator
---

# First steps with Edgelet Kube

This page shows what to do after you [install Edgelet Kube](installation.md): check the node, connect from another computer, and run a first workload. It is for operators.

## Check the node

```bash
sudo edgelet-kube kubectl get nodes
sudo edgelet-kube kubectl get pods -A
```

The node is `Ready`. The pods of the add-ons can take some minutes, because their images are downloaded first.

`edgelet-kube kubectl` always works on the host. The installer also adds `kubectl`, unless the host already has it.

## Use kubectl from another computer

1. Copy `/etc/edgelet-kube/edgelet-kube.yaml` to that computer. This file gives full control of the cluster, so keep it private.
2. In the copy, replace `127.0.0.1` with the address of the host.
3. If you connect with a DNS name, or with an address the node does not know, add it to `tls-san` in the [configuration](configuration.md) and restart the service.

To give someone else access, don't share this file. See [Give a user limited rights](access.md#give-a-user-limited-rights).

## Run a first workload

```bash
sudo edgelet-kube kubectl create deployment web --image=nginx
sudo edgelet-kube kubectl rollout status deployment web
sudo edgelet-kube kubectl expose deployment web --port=80 --type=NodePort
sudo edgelet-kube kubectl get service web
```

The second command waits until the pod is ready. This can take a minute or more on a fresh node.

Open `http://HOST_ADDRESS:PORT`. `HOST_ADDRESS` is the address of the host. `PORT` is the port between 30000 and 32767 that the last command shows.

To remove the workload:

```bash
sudo edgelet-kube kubectl delete service,deployment web
```

## Next steps

- [Deploy applications on Edgelet Kube](deploy-applications.md)
- [Back up and restore Edgelet Kube](backup.md)
- [Edgelet Kube add-ons](add-ons.md)
