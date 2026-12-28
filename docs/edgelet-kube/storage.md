---
title: Edgelet Kube storage
description: "How the default storage class of Edgelet Kube keeps volumes on the disk of the host, what it does not do, and how to use another disk."
audience: operator
---

# Edgelet Kube storage

This page describes where Edgelet Kube keeps volumes and what to plan for. It is for operators. To use a volume in an application, see [Keep application data on Edgelet Kube](application-data.md).

The storage class `local-path` is the default. It creates each volume as a directory on the host, below `/var/lib/edgelet-kube/storage`.

## What to know

- The volume is created when the first pod uses it. Until then the claim is `Pending`.
- The size is not enforced. A pod can fill the disk of the host.
- When someone deletes the claim, the volume and its data are deleted too.
- Volumes are not replicated. If the disk fails, the data is gone.
- `edgelet-kube backup` does not include volumes. Back them up with a tool of their own.

## Use another disk

Set `default-local-storage-path` to a directory on that disk and restart the service. Volumes that you create from then on go there. Existing volumes stay where they are.

On a host with SELinux, run `sudo edgelet-kube selinux install` after the change. See [Edgelet Kube container security](container-security.md#selinux).
