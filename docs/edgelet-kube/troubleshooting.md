---
title: Troubleshoot Edgelet Kube
description: "Messages of the Edgelet Kube installer and server with their cause and fix, pod events, network and backup problems, and what to collect."
audience: operator
---

# Troubleshoot Edgelet Kube

This page lists messages and symptoms on an Edgelet Kube host, with the cause and the fix. It is for operators. For a pod that fails because of its image or its program, see [Troubleshoot applications on Edgelet Kube](troubleshoot-applications.md).

Start with the [log of the service](operations.md#restart-the-service-and-read-the-log). Most problems stop the server at the start, with one line that says why.

## The installer or the server stops

| Message or symptom | Cause | What to do |
| --- | --- | --- |
| `cgroup v2 is not mounted at /sys/fs/cgroup` | The host uses cgroup v1, or both versions. | Follow the cgroup steps in [Prepare the host](installation.md#prepare-the-host). |
| `cgroup controllers ... are not available` | The kernel has them turned off. | Turn them on in the kernel command line, for example with `cgroup_enable=memory`, and reboot. |
| `the kernel module br_netfilter is missing` | A small system image lacks the extra kernel modules, such as a cloud image of AlmaLinux 10. | Install the package that the message names. Then run the script again. |
| `port 6443 is in use` | Another program uses the port. | Stop it, or set `https-listen-port`. |
| `port 10250 is in use` | Another program uses the port of the kubelet. | Stop it. |
| `another Kubernetes runs on this host`, `the network interface cni0 exists` | Another Kubernetes runs here, or was not fully removed. | Uninstall it and reboot. |
| `does not match SHA256SUMS` | The download is damaged or incomplete. | Run the script again. |
| `unknown config key` | The key has a spelling error, or belongs to another product. | Compare it with [Edgelet Kube configuration](configuration.md). |
| `node-name is ..., but this node was created as ...` | `node-name` was changed. | Set the old name again, or remove the setting. |
| `Service "kube-dns" is invalid: ... may not change once set` | The Service network or the DNS address was changed for an existing cluster. | Set the old value again and restart the service. |
| `secrets encryption is on, ... is absent` | Encryption was turned on for an existing cluster. | Set `secrets-encryption` back to `false`. |
| `secrets encryption is off and ... is present` | Encryption was turned off for an existing cluster. | Set `secrets-encryption` back to `true`. |
| `SELinux: ...` | The policy module or `container-selinux` is missing. | Run `sudo edgelet-kube selinux install`. |
| `... ended, so the server stops` | A component of the server ended. The message names it and gives the reason. | Fix the reason. The init system can then start the server again. Your pods keep running. |

## Pods don't run

Run `sudo edgelet-kube kubectl describe pod POD_NAME` and read the events at the end. `POD_NAME` is the name of the pod. A pod that waits for a place has the event `FailedScheduling`. The table shows the first word of its message.

| Event or symptom | Cause | What to do |
| --- | --- | --- |
| `InsufficientResources` | The requests of all pods are more than the node has, or the node has its maximum number of pods. The message names what is missing, such as `cpu` or a GPU. | Lower the requests, or stop other pods. For a GPU that is not in use, check its device plugin. |
| `HostPort` | Another pod uses the same host port. | Change one of the ports. |
| `Cordoned` | The node is set to take no more pods. | Run `sudo edgelet-kube kubectl uncordon NODE_NAME` with the name of the node. |
| `Taint`, `NodeSelector`, `NodeAffinity` | The pod does not allow this node. | Change the pod, or the labels and taints of the node. |
| `Pressure` | Memory, disk or process IDs of the host are nearly used up. | Free some. For disk, delete old files and backups. |
| Event `SchedulingGates` | The pod has scheduling gates. | Remove the gates. The controller that set them normally does this. |
| The pod is `Pending` without an event | The pod names a volume claim or a storage class that does not exist. | Create the claim, or correct its name or its storage class. |
| `ErrImagePull`, `ImagePullBackOff` | The host can't reach the registry, or the login is wrong. | Check `registries.yaml`, or [add an image archive](installation.md#install-without-internet-access). |
| A volume claim stays `Pending` | No pod uses it yet. | This is normal. Start the pod. |

## Network

| Symptom | Cause | What to do |
| --- | --- | --- |
| Services don't answer on a system based on RHEL 10 | A netfilter module is missing. | Install `kernel-modules-extra` and reboot. |
| `dig` or `nslookup` crashes in a pod on Ubuntu 26.04 | AppArmor profiles of Ubuntu stop version 9.18 of these programs. DNS itself works. | Use [another way to test DNS](container-security.md#dig-and-nslookup-on-ubuntu-2604). |
| `NetworkPolicy objects have NO effect` in the log | The kernel has no ipset support. | Load the modules from [Kernel settings](installation.md#kernel-settings). Then restart the service. |
| `kubectl` from outside reports a certificate that is not valid for the address | The address is not in the API certificate. | Add it to `tls-san` and restart the service. |
| Pods can't reach an IPv6 address | The pod network is IPv4 only. | Use an IPv4 address. |

## Backup, restore and upgrade

| Message | What to do |
| --- | --- |
| `exists already. Name a new file` | Use another file name for the backup. |
| `the edgelet-kube server or a restore is running` | Stop the service, or wait until the restore ends. |
| `another backup or restore of this node is running` | Wait until it ends. |
| `a restore was interrupted` | Start the server once to finish it. Then make the backup. |
| `an earlier restore was interrupted and is finished now` | Your file was not restored yet. Run the same command again. |
| `the backup failed, so nothing was changed` | Read the lines above it. Often the disk is full. |
| `the server runs, but there is no cluster in ...` | The upgrade found no data to save. Check `data-dir` in the settings. Use `--no-backup` only if you don't need a rollback. |
| `this host already has the version from before the last upgrade` | The rollback was done already. The message names the command that restores the cluster of that time again. |
| `to go back to the version in ..., use --rollback` | Don't install the saved old binary by hand. Run the script with `--rollback`. |

## Collect information for a report

Report a problem in the [issues](https://github.com/eclipse-iofog/edgelet/issues). Add:

- The log of the service
- The output of `edgelet-kube kubectl version`
- The output of `edgelet-kube kubectl get nodes,pods -A -o wide` and `edgelet-kube kubectl get events -A`
- `/etc/edgelet-kube/config.yaml`, without passwords
- The Linux distribution, the init system, the kernel version (`uname -r`) and the architecture

Remove names and addresses that you don't want to make public. Never send a backup file or `edgelet-kube.yaml`. They give full control of the cluster.
