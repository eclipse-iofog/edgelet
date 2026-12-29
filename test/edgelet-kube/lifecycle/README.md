# edgelet-kube lifecycle suite

Checks what happens to a cluster and its pods when edgelet-kube is restarted, killed, upgraded, restored or removed, or the host reboots. The same cases run on Ubuntu (systemd), Alpine (OpenRC) and AlmaLinux (systemd with SELinux enforcing).

> **Operator docs:** [docs/edgelet-kube](../../../docs/edgelet-kube/)

## Run it

```bash
./test/edgelet-kube/lifecycle/run-all.sh                      # Ubuntu, VM edgelet-kube-ubuntu
./test/edgelet-kube/lifecycle/run-all.sh --node=alpine        # VM edgelet-kube-alpine
./test/edgelet-kube/lifecycle/run-all.sh --node=almalinux     # VM edgelet-kube-almalinux
./test/edgelet-kube/lifecycle/run-all.sh --skip-build --case=upgrade,backup
```

Each case starts with a new cluster: it removes edgelet-kube and its data from the VM. The reboot case restarts the VM.

## Cases

| Case | What must be true |
| --- | --- |
| `restart` | Three restarts, and a stop followed by a start, keep the same pod processes |
| `crash` | containerd killed, the server killed: both come back, with the same pod processes. Five containerd crashes within five minutes end the server, and the init system starts it again |
| `policy` | A call to a Service without a ready pod is refused at once. A new pod that gets the address of an old one is reached at once. A NetworkPolicy blocks and allows, also while the server is stopped and while it starts. A deleted policy and `disable-network-policy` open the pod again |
| `reboot` | Each pod gets SIGTERM and starts once after the boot, without a registry. A stored NetworkPolicy is active |
| `backup` | A restore brings the cluster back, on the same node and on a new installation. A damaged file is refused and changes nothing. A restore is refused while the server runs |
| `upgrade` | An upgrade keeps the same pod processes. `--rollback` restores the binary and the cluster, and each pod restarts once. A second rollback, and one after `--no-backup`, are refused |
| `crictl` | `ps`, `pods`, `images`, `exec`, `inspect`, `stats`, `logs` and `stop` work, also when a config file names another runtime |
| `security` | Containers have the default seccomp filter, unless `seccomp-default` is `false`. They have an AppArmor profile or an SELinux label where the host supports it |
| `uninstall` | No process, service, mount, bridge, network namespace or firewall rule is left. The data stays for the next install, unless `--remove-data` is given |

Not covered: addons, an external datastore, and a restore from another version of Kubernetes unless `--old-bin` names one.

## How it checks

Two pods, `life-a` and `life-b`, write `start` to a file on the host when they start, and `term` when they get SIGTERM. The counts show how often each one ran and whether it ended cleanly. Processes are compared by PID and start time. `life-b` connects to `life-a` for the network policies.

The scripts that run on the node use only `sh` and BusyBox tools (`lib/guest.sh`).

## Options

| Option or variable | Meaning |
| --- | --- |
| `--old-bin=FILE` | Binary that the upgrade case starts from. Default: a copy of the build with one more byte, which the installer takes for another version |
| `--image-archive=FILE` | Images for a node that can't reach a registry: `docker.io/library/alpine:3.19` and the pause image |
| `READY_SEC` | Longest time for a node and its pods to work (default 300) |
