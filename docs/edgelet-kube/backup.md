---
title: Back up and restore edgelet-kube
description: "Save the state of an edgelet-kube node to one file, and restore it on the same host or on another one."
audience: operator
---

# Back up and restore edgelet-kube

This page shows how to save an edgelet-kube node to one file and how to restore it, on the same host or on another one.

Take a backup while the server runs. Restore it while the server is stopped:

```bash
sudo edgelet-kube backup /mnt/usb/site-1.backup     # while the server runs
sudo systemctl stop edgelet-kube                    # restore needs a stopped server
sudo edgelet-kube restore /mnt/usb/site-1.backup
sudo systemctl start edgelet-kube
```

- The backup has the cluster database, the certificates and keys, and the settings in `/etc/edgelet-kube`. It also has the encryption key of the Secrets. Anyone who has the file controls the cluster. It is readable by root only. Keep copies in a safe place.
- Volumes, images, and an external datastore are not in it. Back them up with their own tools.
- `restore` checks the whole file before it changes anything. Then it stops the pods and puts the backup in place, the settings included. What was there before stays beside it with the ending `.before-restore`, until the next restore.
- After a restore that was interrupted, the next start of the server finishes it.
- A backup also works on another host, with the same or a newer version of edgelet-kube. Install with `--no-start` and restore. If `node-ip` or `advertise-address` is set, change it in the restored settings. Then start. Do not run both hosts at the same time.
- A node keeps the name of its first start, also after a new host name or on another host. A `node-name` that differs from it is an error.

The installer also saves the cluster before each upgrade. See [Upgrade and roll back](installation.md#upgrade-and-roll-back).
