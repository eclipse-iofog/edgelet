---
title: Troubleshoot applications on Edgelet Kube
description: "Find out why a pod does not run or does not answer on Edgelet Kube, with the events, logs and causes that you can check yourself."
audience: developer
---

# Troubleshoot applications on Edgelet Kube

This page helps you find out why an application does not run or does not answer. It is for developers with access to their own namespace. Operators find problems of the server in [Troubleshoot Edgelet Kube](troubleshooting.md).

## Look at the pod

These four commands answer most questions. `POD_NAME` is the name of the pod from the first one:

```bash
kubectl get pods
kubectl describe pod POD_NAME
kubectl logs POD_NAME
kubectl logs POD_NAME --previous
```

`describe` shows the events at the end. For a pod that waits for a place, the event is `FailedScheduling`, and its message starts with the cause. `--previous` shows the log of the container before the last restart.

To look inside a running container:

```bash
kubectl exec -it POD_NAME -- sh
```

## Causes and fixes

| What you see | Cause | What to do |
| --- | --- | --- |
| `Pending`, `InsufficientResources` | The requests don't fit on the server, or it has its maximum number of pods. The message names what is missing, such as `cpu` or a GPU. | Lower the requests, or stop something else. |
| `Pending`, `HostPort` | Another pod has this host port. | Use a Service instead of a host port. |
| `Pending`, `NodeSelector`, `NodeAffinity` or `Taint` | The pod asks for another kind of server. | Remove the rule from the pod. |
| `Pending`, `Cordoned` or `Pressure` | The server takes no more pods, or has no memory or disk left. | Ask the operator. |
| `Pending` without an event | The pod names a volume claim or a storage class that does not exist. | Create the claim, or correct its name or its storage class. |
| `ErrImagePull`, `ImagePullBackOff` | The image name or the login is wrong, or there is no internet access. | Check the name. Ask the operator about the registry. |
| `exec format error` in the log | The image is for another processor. | Build the image for the processor of the server, such as arm64. |
| `CrashLoopBackOff` | The program ends again and again. | Read the log with `--previous`. |
| `OOMKilled` | The container needed more than its memory limit. | Raise the limit, or fix the program. |
| `Operation not permitted` in the log | The default seccomp filter can block a system call. | See [Edgelet Kube container security](container-security.md#defaults). |
| `dig` or `nslookup` ends with `kill: Permission denied` and `Segmentation fault` | On Ubuntu 26.04, AppArmor profiles of the server stop version 9.18 of these programs. | Use [another way to test DNS](container-security.md#dig-and-nslookup-on-ubuntu-2604). |
| `Permission denied` on a `hostPath` directory | On a server with SELinux, the directory needs a label. | Ask the operator to [label it](container-security.md#label-a-host-directory). |
| Running, but not reachable | The Service finds no ready pod. | Run `kubectl get endpointslices`. Compare the labels, and check the readiness probe. |

If this does not help, send the operator the output of `kubectl describe pod POD_NAME` and `kubectl get events`.
