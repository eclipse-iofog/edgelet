# Workload continuity integration tests

Operator guide: [docs/edgelet/workload-continuity.md](../../docs/edgelet/workload-continuity.md)

## Test matrix

| Case | Script | When | Pass criteria |
|------|--------|------|---------------|
| **docker-restart** | `docker-restart.sh` | leave-running policy | `restart edgelet` → same Docker container IDs; MS running |
| **engine-lifecycle regression** | (regression) | after leave-running | `test/engine-lifecycle/run-all.sh` still green |
| **embedded-restart** | `embedded-restart.sh` | embedded engine | `restart edgelet`, then a stop and a later start → same containers, same processes. They also run while the service is stopped |
| **embedded-crash** | `embedded-crash.sh` | embedded engine | containerd killed, then the daemon killed → both come back; same containers, same processes |

## Runner

```bash
./test/workload-continuity/run-all.sh
./test/workload-continuity/run-all.sh --case=docker-restart
./test/workload-continuity/run-all.sh --case=embedded-restart
./test/workload-continuity/run-all.sh --case=embedded-crash
./test/workload-continuity/run-all.sh --skip-build    # after test/embedded/build.sh
./test/workload-continuity/run-all.sh --skip-setup     # lima/lima deps already installed
```

`run-all.sh` builds **once** (`test/embedded/build.sh`), then:

1. **docker / engine-lifecycle:** `engine-lifecycle/setup.sh` → `vm-start` → docker engine + MS deploy → tests
2. **embedded:** `embedded/vm-start` → `install.sh --container-engine=edgelet` + MS deploy → tests

## Install path

Embedded cases use the **production install path** shared with embedded IT:

- `test/lima/lib/install-embedded.sh` → `install.sh --container-engine=edgelet`
- One service, `edgelet`, runs the daemon and embedded containerd
- No manual bpf/crun prep in suite scripts

The install is skipped only when the VM already runs the binary in `build/`.

## Ready check

`test/lima/lib/embedded-gate.sh` waits for all of:

- `systemctl is-active edgelet`
- no `/etc/systemd/system/edgelet-containerd.service` (earlier versions had this second service)
- `/run/edgelet/containerd.sock`
- `runtime.engine: edgelet` and `runtime.engineReady: true` in `edgelet system status`

It identifies a container by its ID, the PID of its first process and the start time of that process.

## Lima VMs

| VM | Purpose |
|----|---------|
| `edgelet-engine-lifecycle` | docker-restart + engine-lifecycle regression |
| `iofog-test` | embedded engine via `install.sh` |

## Related suites

| Suite | Runner | VM |
|-------|--------|-----|
| embedded (cgroups v2) | `../embedded/run-all.sh` | `iofog-test` |
| **embedded-cgroup-v1** | `../embedded/run-all-cgroup-v1.sh` | `iofog-test-v1` |
| engine-lifecycle | `../engine-lifecycle/run-all.sh` | `edgelet-engine-lifecycle` |
| init | `../init/run-all.sh` | `iofog-test`, Alpine OpenRC |

Top-level orchestrator:

```bash
./test/run-all.sh --suite=workload-continuity
./test/run-all.sh --suite=embedded
./test/run-all.sh --suite=embedded-cgroup-v1
./test/run-all.sh --suite=unit
```
