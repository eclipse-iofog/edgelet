# Lifecycle suite

Checks what happens to running microservices when Edgelet is upgraded, stopped, killed, removed or the host reboots. It uses the embedded engine and runs the same cases on Ubuntu (systemd) and Alpine (OpenRC).

> **Operator doc:** [docs/edgelet/workload-continuity.md](../../docs/edgelet/workload-continuity.md)

## Run it

```bash
./test/lifecycle/run-all.sh                       # Ubuntu, VM iofog-test
./test/lifecycle/run-all.sh --node=alpine         # Alpine, VM edgelet-openrc
./test/lifecycle/run-all.sh --skip-build --case=upgrade --from=v1.1.5
./test/lifecycle/run-all.sh --skip-build --case=drain,reboot
```

Each case starts with a clean install: it removes Edgelet and its data from the VM. The reboot case restarts the VM.

## Cases

| Case | What must be true |
| --- | --- |
| `upgrade` | From each release in `--from`: upgrade, rollback, upgrade again. Microservices keep running when the release can hand over. Otherwise each stops cleanly and starts once, and an upgrade whose drain fails changes nothing. An upgrade leaves one service; a rollback restores the second one if the release had it. An upgrade between two installs of the new build keeps the same processes, and with `--drain` each microservice restarts once |
| `crash` | containerd killed, the daemon killed: both come back, with the same container processes. Five containerd crashes within five minutes end the daemon, and the init system starts it again |
| `drain` | A stop of the service leaves microservices running. `edgelet shutdown --drain` and `shutdownPolicy: drain-all` stop them cleanly |
| `reboot` | Each microservice gets SIGTERM and starts once after the boot, also when the registry can't be reached |
| `uninstall` | No process, service file, bridge, network namespace or mount is left. Without `--remove-data`, a new install brings the microservices back |
| `remove` | `edgelet ms rm` by name, also during a restart or a deploy. An unknown name gives an error |
| `settings` | Values without quotes work, an out-of-range value stops the start with a clear error, and the seccomp filter is on unless `seccompDefault` is `off` |

Not covered: upgrades and changes that come from a Controller, and Docker or Podman nodes.

## How it checks

Two microservices, `life-a` and `life-b`, write `start` to a file on the host when they start, and `term` when they get SIGTERM. The counts show how often each one ran and whether it ended cleanly. Container processes are compared by container ID, PID and start time.

The scripts that run on the node use only `sh` and BusyBox tools (`lib/guest.sh`).

## Options

| Option or variable | Meaning |
| --- | --- |
| `--from=VERSIONS` | Releases for the upgrade case (default `v1.1.5,v1.2.0-rc.3`). They are downloaded once to `build/releases/VERSION/`. For a release that can't be downloaded, put its binary and `install.sh` there |
| `EDGELET_GITHUB_REPO` | Repository for these downloads, as in `install.sh` |
| `--image-archive=FILE` | Loads the test images from an archive, for a node that can't reach a registry. It must hold `alpine:3.19` and the pause image |
| `READY_SEC` | Longest time for a node to become ready (default 240) |
| `OFFLINE_START_SEC` | Longest time to start the microservices without a registry (default 45) |
