---
title: Operate Edgelet Kube
description: "Restart Edgelet Kube and read its log with each init system, stop the pods, shut the host down cleanly, and look at containers and images."
audience: operator
---

# Operate Edgelet Kube

This page covers the daily work on an Edgelet Kube host: the service, its log, the pods at a shutdown, and the containers. It is for operators.

## Restart the service and read the log

The service is named `edgelet-kube` and starts with the host. When you stop or restart it, your pods keep running. Only the API and the control of the pods are away. A stop can take up to 40 seconds.

| Init system | Restart | Log |
| --- | --- | --- |
| systemd | `systemctl restart edgelet-kube` | `journalctl -u edgelet-kube` |
| OpenRC | `rc-service edgelet-kube restart` | `/var/log/edgelet-kube.log` |
| SysV init | `/etc/init.d/edgelet-kube restart` | `/var/log/edgelet-kube.log` |
| BusyBox init | `/etc/init.d/S99edgelet-kube restart` | `/var/log/edgelet-kube.log` |
| runit | `sv restart edgelet-kube` | `/var/log/edgelet-kube.log` |
| s6 | `s6-svc -r /run/service/edgelet-kube` | `/var/log/edgelet-kube.log` |

The server keeps the log file at five files of 10 MiB.

## Stop the pods

Stop the service first. Then run:

```bash
sudo edgelet-kube stop-pods
```

Pods get their grace period, 60 seconds at most. They come back when you start the service again.

## Shut down the host

What happens to the pods depends on the init system:

| Init system | Pods at a host shutdown |
| --- | --- |
| systemd | Stopped by systemd |
| OpenRC, SysV init, BusyBox init, runit | Get their grace period, 60 seconds at most |
| s6 | Killed. To stop them cleanly, stop the service and run `edgelet-kube stop-pods` first. |

## Look at containers and images

```bash
sudo edgelet-kube crictl ps
sudo edgelet-kube crictl images
sudo edgelet-kube crictl logs CONTAINER_ID
```

`CONTAINER_ID` is in the first column of `crictl ps`. `crictl` needs the running service.

The kubelet deletes unused images by itself when the disk gets full. To delete all images that no container uses:

```bash
sudo edgelet-kube crictl rmi --prune
```
