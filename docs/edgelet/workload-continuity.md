---
title: Edgelet workload continuity
description: What happens to running microservices when Edgelet restarts, upgrades, stops or changes engine, and how to keep workloads up.
audience: operator
---

# Edgelet workload continuity

This page explains when Edgelet keeps microservices running and when it stops them: on a restart of the daemon, an upgrade, a shutdown or an engine change. It is for operators who plan maintenance on nodes.

## Principle

One service, `edgelet`, runs the daemon. With the embedded engine it also runs containerd. A stop, restart or upgrade of the service leaves microservices running, with every engine. The next start takes them over: same container ID, no second copy.

| Event | Microservices |
|-------|---------------|
| `systemctl restart edgelet`, or a stop and a later start | Keep running |
| Crash of the daemon or of embedded containerd | Keep running, see [After a crash](#after-a-crash) |
| Upgrade or rollback between versions that can hand over | Keep running, see [Upgrades](#upgrades) |
| `edgelet shutdown --drain` (embedded engine) | Stopped cleanly |
| Shutdown or reboot of the host (embedded engine) | Stopped cleanly, started again after the boot |
| Uninstall | Stopped cleanly |
| Change of `containerEngine` | Created again, see [Change the container engine](container-engine-lifecycle.md) |

With `docker` or `podman`, the host engine runs the containers and decides what happens to them at a host shutdown.

## Shutdown policy

`shutdownPolicy` in `/etc/edgelet/config.yaml` sets what a stop of the service does:

```yaml
shutdownPolicy: leave-running   # default; drain-all stops microservices at every service stop
shutdownGracePeriodSeconds: 90  # time for a drain; a service stop waits 90 seconds at most
```

`drain-all` applies to every stop and restart of the service. An upgrade between versions that can hand over still keeps microservices running. A drain sends SIGTERM first and SIGKILL to what is left. Microservices that lock a file on a persistent volume get more time than the default of 10 seconds.

Check a restart:

```bash
sudo systemctl restart edgelet
edgelet ms ls
edgelet system status -o json | jq '."runtime.agentPhase", ."runtime.shutdownPolicy"'
```

### Stop microservices for maintenance

Before a backup of volumes or work on the image store, stop the microservices too. This works with the embedded engine. Stop the service at once after the drain, or the init system starts the daemon again after a few seconds, and the microservices with it:

```bash
sudo sh -c 'edgelet shutdown --drain; systemctl stop edgelet'
```

On OpenRC, use `rc-service edgelet stop` for the second command. With `docker` or `podman`, stop the containers with the engine's own command.

### Host shutdown

With the embedded engine, the service script asks the daemon to stop microservices when the host shuts down or reboots, whatever `shutdownPolicy` says. This works on systemd, OpenRC, procd, SysV, Upstart and runit. On s6, a host shutdown doesn't stop them first; run the command above before you shut down.

## After a crash

When embedded containerd exits, Edgelet starts it again after one second and takes the running microservices over. They keep running, with the same container IDs. Containerd that gives no answer for two minutes is killed and started again in the same way. After five exits within five minutes the daemon ends, so that the init system can start it again. Microservices also keep running when the daemon is killed and started again.

Some containers cannot be taken over. Edgelet stops them before it starts containerd, and then starts each of them once. This applies to every restart of the service, not only to a crash:

- WebAssembly containers whose shim cannot hand them to a new containerd.
- WebAssembly containers whose shim has ended.
- Containers that containerd does not know, for example those that an earlier Edgelet version left running next to their replacement. They get SIGTERM, up to 10 seconds to end, then SIGKILL. Edgelet does not use the stop signal set in the image.

After a reboot of the host, Edgelet clears the old runtime state and starts every microservice again.

## Nodes with a second service

Earlier versions, such as v1.1.5, ran embedded containerd in a second service, `edgelet-containerd`, on systemd and OpenRC. The current `install.sh` stops and removes that service, and `edgelet` runs containerd from then on.

An upgrade from the Controller runs the `install.sh` that is on the node. If that script is older, the node keeps both services after the upgrade. Edgelet works with both. The upgrade also puts the current script on the node, so the next upgrade removes the second service. To do it now, run the script again for the installed version:

```bash
sudo sh /usr/share/edgelet/install.sh --upgrade --version=<installed-version>
```

Settings for the second service, such as a proxy in `/etc/conf.d/edgelet-containerd` or a drop-in in `edgelet-containerd.service.d`, no longer apply after the move. Set them for the `edgelet` service.

While both services exist, `systemctl stop edgelet-containerd` stops all microservices cleanly before containerd ends, and `systemctl restart edgelet` leaves them running.

## Status during control restart

- Brief MS UNKNOWN on the controller dashboard is OK.
- Local status exposes `runtime.agentPhase=restarting` during control stop/start.
- Field-agent status POST annotates MS entries with `controlRestart: true`: posts are not suppressed.

## Engine change

A change of `containerEngine` stops the microservices on the old engine and creates them again on the new one.

## Upgrades

`edgelet version --verbose` prints `workload handover: yes` when a version can hand microservices over.

| Upgrade or rollback | Microservices |
|--------|---------|
| Both versions can hand over | Keep running |
| One of the two cannot, for example v1.1.5 | Stopped cleanly before the change, then each starts once |
| `--drain`, or a new `--container-engine` | Stopped cleanly before the change |
| `docker` or `podman` | Keep running |

If the microservices do not stop, the script ends with an error and the installed version stays. See [Install Edgelet](installation.md#upgrades-and-running-microservices).

## Integration tests

```bash
./test/workload-continuity/run-all.sh
./test/workload-continuity/run-all.sh --case=docker-restart
./test/workload-continuity/run-all.sh --case=embedded-restart
./test/workload-continuity/run-all.sh --case=embedded-crash
```

### Related regression suites

| Suite | Runner | VM |
|-------|--------|-----|
| workload-continuity | `test/workload-continuity/run-all.sh` | `edgelet-engine-lifecycle`, `iofog-test` |
| lifecycle: upgrade, crash, drain, reboot, uninstall | `test/lifecycle/run-all.sh` | `iofog-test`, `edgelet-openrc` |
| embedded (v2) | `test/embedded/run-all.sh` | `iofog-test` |
| embedded-cgroup-v1 | `test/embedded/run-all-cgroup-v1.sh` | `iofog-test-v1` (hybrid v1) |

Unified orchestrator: `./test/run-all.sh` (see [test/workload-continuity/README.md](../../test/workload-continuity/README.md)).
