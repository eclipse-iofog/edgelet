---
title: Edgelet workload continuity
description: What happens to running microservices when Edgelet restarts, upgrades, stops or changes engine, and how to keep workloads up.
audience: operator
---

# Edgelet workload continuity

This page explains when Edgelet keeps microservices running and when it stops them: on a restart of the daemon, an upgrade, a shutdown or an engine change. It is for operators who plan maintenance on nodes.

## Principle

Restarting `edgelet` (control plane) must not stop microservice containers unless you restart the runtime unit or perform a cold engine change (see [Change the container engine](container-engine-lifecycle.md)).

| Layer | systemd unit | Owns |
|-------|--------------|------|
| Data plane | `edgelet-containerd.service` | embedded containerd, CRI socket, MS containers |
| Control plane | `edgelet.service` | supervisor, Controller client, EdgeletAPI, reconcile |

docker / podman: the host engine is the data plane. Edgelet does not stop MS on control restart.

## docker / podman (leave-running)

Default `shutdownPolicy=leave-running` for external engines.

| Action | MS containers |
|--------|---------------|
| `systemctl restart edgelet` | Keep running: same container ID |
| `edgelet shutdown` (control stop) | No drain: reconcile reattaches on start |

Config (`/etc/edgelet/config.yaml`):

```yaml
shutdownPolicy: leave-running   # default for docker/podman
shutdownGracePeriodSeconds: 90  # used for optional maintenance / data-plane stops
pruningFrequency: 24            # hours between image + unused-local-model prune cycles (not persistent VOLUME data)
watchdogEnabled: true           # orphan container cleanup; also deletes local models and refuses local Model apply
```

Verify after control restart:

```bash
docker ps --filter label=iofog.org/microservice-uuid
edgelet system status -o json | jq '."runtime.agentPhase", ."runtime.shutdownPolicy"'
```

Reattach uses labels + DB: not Docker `RestartPolicy`.

## embedded engine (runtime split)

Production embedded installs use two units:

```bash
systemctl restart edgelet              # control only — MS survive
systemctl restart edgelet-containerd   # data plane — MS stop then reconcile
```

Cgroup bootstrap runs in `edgelet runtime-bootstrap` on the containerd unit. Control unit attach-only (`EDGELET_RUNTIME_SPLIT=1`).

systemd coupling: `edgelet-containerd.service` is not `PartOf=edgelet.service`. Stopping or restarting only `edgelet` leaves the data plane running.

Data-plane stop: `systemctl stop edgelet-containerd` (OpenRC: `rc-service edgelet-containerd stop`; other inits signal the same `edgelet runtime-bootstrap` process) drains labeled workloads through CRI while containerd is still up. Drain does not use the control-plane socket. The systemd stop budget is 120 seconds.

1. Grace. CRI stop (SIGTERM). Workloads that exclusive-lock a file on a persistent volume get a longer stop timeout than the 10 second runtime default.
2. Release. Remove labeled containers, then their pod sandboxes (only after container delete succeeds). Exited containers are not stopped again.
3. Force. SIGKILL leftover labeled processes and any process still holding `{diskDirectory}/volumes/data/` or `volumes/shared/`, except the data-plane parent, the live containerd child, and shims still attached to its socket.
4. Verify. No non–data-plane process holds those volume trees, and no leftover labeled task remains.
5. Verify pass. Write `/run/edgelet/drain-verified`, stop containerd, then `edgelet runtime reap-orphans` may reap shims (reap runs only after containerd stops).
6. Verify fail, timeout, or incomplete drain. Containerd is left running and shims are not reaped. `runtime-bootstrap` clears the drain hold and stays in its signal loop (the unit remains active). Journal module `RUNTIME_BOOTSTRAP` records `drain_verify_failed`, `drain_timeout`, or `drain_degraded`, often with `leaving containerd running`.

Control-only restart (`systemctl restart edgelet`, or a thin OTA whose ready embed hash already matches) leaves workloads running.

`edgelet runtime drain` still drains through the control plane when it is up. `edgelet runtime drain --direct` is the CRI path used when the control socket is down. `reap-orphans` skips when `/run/edgelet/drain-verified` is absent, unless you add `--force`.

Full embedded shutdown (backup, uninstall, wipe):

```bash
sudo systemctl stop edgelet-containerd.service edgelet.service
```

### Unit dependency (systemd)

```mermaid
flowchart LR
  subgraph data [edgelet-containerd.service]
    bootstrap[runtime-bootstrap]
    ctd[containerd + MS]
  end
  subgraph control [edgelet.service]
    sup[supervisor reconcile]
  end
  bootstrap --> ctd
  control -->|Wants + After| data
  control -->|CRI attach| ctd
```

| Unit | `Wants` / `After` | Bootstrap |
|------|-------------------|-----------|
| `edgelet-containerd.service` | `network-online.target` | `edgelet runtime-bootstrap` |
| `edgelet.service` | `edgelet-containerd.service` | attach-only (no subtree mutation) |
| openrc `edgelet-containerd` | `before edgelet` | light `cgroup-preflight` in `start_pre` |

### After a crash

When embedded containerd exits, Edgelet starts it again after one second and takes the running microservices over. They keep running, with the same container IDs. Containerd that gives no answer for two minutes is killed and started again in the same way. After five exits within five minutes the process ends, so that the init system can start it again. Microservices also keep running when `edgelet runtime-bootstrap` or the daemon is killed and started again.

Some containers cannot be taken over. Edgelet stops them before it starts containerd, and the control plane then starts each of them once:

- WebAssembly containers whose shim cannot hand them to a new containerd.
- WebAssembly containers whose shim has ended.
- Containers that containerd does not know, for example those that an earlier Edgelet version left running next to their replacement. They get SIGTERM, up to 10 seconds to end, then SIGKILL. Edgelet does not use the stop signal set in the image.

After a reboot of the host, Edgelet clears the old runtime state and starts every microservice again.

### Wrong-order manual restart (embedded split)

Restart the data plane before the control plane when both units need a restart:

```bash
# Wrong — bypasses After= ordering on manual restart:
systemctl restart edgelet && systemctl restart edgelet-containerd

# Correct:
systemctl restart edgelet-containerd.service
sleep 3
systemctl restart edgelet.service
```

Prefer `stop` then `start` on the data plane when upgrading shims or recovering from embed extract errors: see [Edgelet container engines](container-engine.md#restart-the-data-plane-and-upgrade-shims) and [Troubleshoot Edgelet](troubleshooting.md#embed-bundle--data-plane-restart).

### Data-plane crash loop (`file exists`)

Repeated `edgelet-containerd` restarts can fail with `rename extracted bundle: file exists` (fixed in current builds; recovery ladder in troubleshooting). While the data plane is down, the controller MS list may look stale: local `edgelet ms ls` reflects last-known DB state until CRI reattaches.

## Before runtime split (monolithic embedded)

Until `edgelet-containerd.service` is active with runtime split, a monolithic `systemctl restart edgelet` still drains MS (`shutdownPolicy=drain-all` default). Expect brief MS outage.

With `shutdownPolicy: leave-running`, a monolithic Edgelet skips the drain. Containerd stops with the daemon, and the microservices keep running until the next start takes them over. The exceptions are listed in [After a crash](#after-a-crash). To stop the microservices cleanly for one stop only, run `edgelet shutdown --drain` and then stop the service at once. Otherwise the init system starts the daemon again after a few seconds, and the microservices with it:

```bash
sudo sh -c 'edgelet shutdown --drain; systemctl stop edgelet'
```

Migration: enable `edgelet-containerd`, install `edgelet.service.d/edgelet.conf` drop-in, restart data plane then control.

## Status during control restart

- Brief MS UNKNOWN on the controller dashboard is OK.
- Local status exposes `runtime.agentPhase=restarting` during control stop/start.
- Field-agent status POST annotates MS entries with `controlRestart: true`: posts are not suppressed.

## Cold engine change (unchanged)

Changing `containerEngine` still requires quiesce, MS cleanup, `pendingRestart`, service restart, and recreate from DB. Workload continuity does not relax this path.

## OTA restart matrix

| Change | Restart |
|--------|---------|
| Thin OTA: ready `data/current` embed hash matches the new binary | `edgelet` only. Workloads stay up. |
| Fat OTA: embed hash changed, or `data/current` is missing or not ready. Both versions can hand microservices over | Stop the data plane without a drain, replace the binary, start the data plane, start control. Workloads stay up. |
| Fat OTA where one of the two versions cannot hand microservices over | Drain and verify, then stop the data plane, replace the binary, start the data plane, start control. Verify failure aborts; the old binary stays and shims are not reaped. |
| docker / podman | Control only. `edgelet-containerd` is not restarted. |

See [Install Edgelet](installation.md#fat-and-thin-upgrades).

## Integration tests

```bash
./test/workload-continuity/run-all.sh
./test/workload-continuity/run-all.sh --case=docker-restart
./test/workload-continuity/run-all.sh --case=embedded-restart
```

### Related regression suites

| Suite | Runner | VM |
|-------|--------|-----|
| workload-continuity | `test/workload-continuity/run-all.sh` | `edgelet-engine-lifecycle`, `iofog-test` |
| embedded (v2) | `test/embedded/run-all.sh` | `iofog-test` |
| embedded-cgroup-v1 | `test/embedded/run-all-cgroup-v1.sh` | `iofog-test-v1` (hybrid v1) |

Unified orchestrator: `./test/run-all.sh` (see [test/workload-continuity/README.md](../../test/workload-continuity/README.md)).
