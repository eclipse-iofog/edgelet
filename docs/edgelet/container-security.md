---
title: Edgelet container security
description: How seccomp, AppArmor and SELinux confine microservices of the embedded engine, and how to turn SELinux on.
audience: operator
---

# Edgelet container security

This page explains how Edgelet confines microservices with the embedded engine (`containerEngine: edgelet`). Docker and Podman use their own settings.

| | What it does | Default |
| --- | --- | --- |
| seccomp | Blocks rare and risky system calls | On. `seccompDefault: "off"` turns it off for the node |
| AppArmor | Limits files, mounts and signals with containerd's default profile | On where the host has AppArmor and `apparmor_parser` |
| SELinux | Separates every microservice from the host and from the others by label | Off. `selinux: "on"` turns it on |

Privileged microservices get none of these. WebAssembly runtimes don't use all of them.

At each start, Edgelet logs one line with the state, for example:

```
Microservice defaults: seccomp on, AppArmor on, SELinux off
```

## A microservice fails with "Operation not permitted"

The seccomp filter can block a system call that the program needs. Set `seccompDefault: "off"` in `config.yaml`, restart the service and create the microservice again. This applies to all microservices on the node.

## Turn SELinux on

The host needs the package `container-selinux`. Installing it can also update the SELinux policy of the host.

```bash
sudo dnf install container-selinux
sudo edgelet shutdown --drain          # stops the microservices
sudo systemctl stop edgelet
sudo edgelet selinux install           # loads the policy and labels the files
sudo vi /etc/edgelet/config.yaml       # selinux: "on"
sudo systemctl start edgelet
```

The first install labels all image files, which can take some minutes. Run `edgelet selinux install` again after a change of `diskDirectory`. `edgelet selinux status` shows the state.

`diskDirectory` must be a real path of its own. `edgelet selinux install` refuses a path with a symbolic link or spaces in it, and a directory of the host such as `/srv`.

A rollback with `install.sh --rollback` also puts back the `config.yaml` from before the upgrade. Check the setting `selinux` afterwards.

If the policy is missing, Edgelet starts without labels and logs a warning.

Microservices created before the switch run without a label until they are created again.

### Bind mounts

With SELinux on, a microservice can't use a host directory that has no container label. Edgelet never changes the label of your directories, because a wrong path can damage the host. Set it yourself, only for directories that containers use alone:

```bash
sudo semanage fcontext -a -t container_file_t '/srv/data(/.*)?'
sudo restorecon -R /srv/data
```

`VOLUME` mappings, models, Knowledge, `tmpfs` mounts and a `/dev/shm` with a set size get their label from Edgelet.

### Turn SELinux off again

Set `selinux: "off"`, restart the service, and create the microservices again. `edgelet selinux remove` unloads the policy module. The uninstaller does the same. The package `container-selinux` stays.
