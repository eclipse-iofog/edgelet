---
title: Back up and restore Edgelet Kube
description: "Save the state of an Edgelet Kube node to one file, and restore it on the same host or on another one."
audience: operator
---

# Back up and restore Edgelet Kube

This page shows how to save an Edgelet Kube cluster to one file and how to restore it, on the same host or on another one. It is for operators.

> **Warning:** Anyone who has a backup file controls the cluster. Only root can read the file. Keep copies in a safe place, away from the host.

## What a backup contains

| In the backup | Not in the backup |
| --- | --- |
| Cluster database (SQLite) | Volumes |
| Certificates and keys, with the encryption key of the Secrets | Container images |
| Settings in `/etc/edgelet-kube` | An external database |

Back up the rest with its own tools.

## Make a backup

Run the command while the server runs:

```bash
sudo edgelet-kube backup /mnt/usb/site-1.backup
```

The command does not replace an existing file. For a daily backup, call it from cron or a systemd timer with the date in the file name. Delete old files yourself.

The installer also saves the cluster before each upgrade. See [Upgrade and roll back](installation.md#upgrade-and-roll-back).

## Restore on the same host

Restore while the server is stopped. On a host with systemd:

```bash
sudo systemctl stop edgelet-kube
sudo edgelet-kube restore /mnt/usb/site-1.backup
sudo systemctl start edgelet-kube
```

[Operate Edgelet Kube](operations.md) lists the service commands of the other init systems.

The restore checks the whole file before it changes anything. Then it stops all pods and puts the backup in place, settings included. What was there before stays beside it with the ending `.before-restore`, until the next restore.

The server can't start while a restore runs. If the restore is interrupted, the next start of the server finishes it.

## Restore on another host

1. Install the same or a newer version of Edgelet Kube with `--no-start`. See [Script options](installation.md#script-options).
2. Restore the backup.
3. If `node-ip` or `advertise-address` is in the restored settings, change it to the new address.
4. Copy your volumes back.
5. Start the service.

The node keeps the name it had on the old host. Never run both hosts at the same time.
