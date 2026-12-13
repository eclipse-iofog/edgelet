---
title: Edgelet runtime modules
description: The modules inside the Edgelet daemon, the order the supervisor starts them in, and a page per module for contributors.
audience: contributor
---

# Edgelet runtime modules

Deep-dive documentation for daemon components under `internal/`. For system overview and diagrams, see [Edgelet architecture](../architecture.md).

## Module startup order

The Supervisor opens SQLite, then starts modules in dependency order. Embedded containerd (when `containerEngine=edgelet`) must be running before Supervisor starts; bootstrap owns that in `cmd/edgelet`.

```mermaid
graph TD
    DB["SQLite Store"]
    SR["StatusReporter"]
    NET["Network Manager"]
    RC["Resource Consumption"]
    FA["Field Agent"]
    PM["Process Manager"]
    GPS["GPS Manager"]
    API["EdgeletAPI"]
    PR["Pruning Manager"]
    EG["Edge Guard"]

    DB --> SR
    SR --> NET
    NET --> RC
    RC --> FA
    FA --> PM
    PM --> GPS
    GPS --> API
    API --> PR
    PR --> EG
```

Approximate sequence in `internal/supervisor/supervisor.go`:

1. Open `store` (`/var/lib/edgelet/edgelet.db`)
2. `statusreporter`: aggregates module and daemon status for Controller POST
3. `network`: host interface management
4. `resourceconsumption`: host resource sampling
5. `fieldagent`: Controller REST client and sync workers
6. `processmanager`: container reconcile (after engine wired)
7. `gps`: NMEA/device integration
8. `edgeletapi`: HTTPS + Unix `/v1/...`
9. `pruning`: scheduled/threshold image + unused-local-model prune (not persistent VOLUME data)
10. `edgeguard`: hardware attestation loop

Host hardware/USB inventory posting (formerly Resource Manager) is removed. Edge Guard stays.

Shutdown reverses the order; `store.Close()` runs last (WAL checkpoint).

Lazy or engine-bound components (not separate Supervisor `Start()` modules):

- `volumemount`: initialized on first use; driven by Controller client sync
- `dnsresolver`: started with edgelet engine
- `healthcheck`: goroutine when `containerEngine=edgelet`
- `proxy`: updated from Controller change feed
- `runtimeapi`: library facade for EdgeletAPI handlers
- `serviceaccount`: reconciled from Process Manager / Controller client
- `modelmanager`: model artifact reconcile (wired from Supervisor / EdgeletAPI)

## StatusReporter module indices

`GET /v1/system/status` exposes `modulesStatus[]` aligned with `internal/utils/constants.go`:

| Index | Module |
|-------|--------|
| 0 | Resource Consumption Manager |
| 1 | Process Manager |
| 2 | Status Reporter |
| 3 | EdgeletAPI |
| 4 | Controller client |
| 5 | *(unused: former Resource Manager; indexes are not reshuffled)* |
| 6 | GPS Manager |

Edge Guard, Pruning, Volume Mount, and SSH Proxy are not in this fixed array; their health surfaces via logs and dedicated status objects.

## Module documentation

### Tier 1: core runtime

| Module | Document |
|--------|----------|
| Supervisor | [Supervisor module](supervisor.md) |
| Controller client | [Controller client module](fieldagent.md) |
| Process Manager | [Process manager module](processmanager.md) |
| EdgeletAPI | [EdgeletAPI module](edgeletapi.md) |
| SQLite Store | [SQLite store module](store.md) |

### Tier 2: security and identity

| Module | Document |
|--------|----------|
| Auth | [Auth module](auth.md) |
| Service Account | [Service account module](serviceaccount.md) |
| Edge Guard | [Edge Guard module](edgeguard.md): operator guide: [Edge Guard hardware attestation](../edgeguard.md) |

### Tier 3: runtime plumbing

| Module | Document |
|--------|----------|
| Container Engines | [Container engines module](engines.md): operator guide: [Edgelet container engines](../container-engine.md) |
| DNS Resolver | [DNS resolver module](dnsresolver.md): operator guide: [Edgelet DNS](../dns.md) |
| Healthcheck Runner | [Healthcheck module](healthcheck.md) |
| Pruning Manager | [Pruning module](pruning.md) |
| Volume Mount Manager | [Volume mount module](volumemount.md) |
| Runtime API Facade | [Runtime API facade module](runtimeapi.md) |

### Tier 4: supporting

| Module | Document |
|--------|----------|
| Status Reporter | [Status reporter module](statusreporter.md) |
| Resource Manager (removed) | [Resource manager (removed)](resourcemanager.md) |
| Resource Consumption | [Resource consumption module](resourceconsumption.md) |
| Network Manager | [Network module](network.md) |
| GPS Manager | [GPS module](gps.md) |
| SSH Proxy Manager | [SSH proxy module](proxy.md) |
| ControlPlane (runtime) | [ControlPlane module](controlplane.md): operator guide: [Run a Controller on an Edgelet node](../control-plane.md) |

## Related operator docs

| Topic | Document |
|-------|----------|
| EdgeletAPI usage | [EdgeletAPI v1 guide](../edgelet-api-v1.md) |
| Controller sync / CP deploy | [Run a Controller on an Edgelet node](../control-plane.md) |
| SQLite backup / wipe | [Edgelet persistence](../persistence.md) |
| Workload volumes | [Edgelet volumes](../volumes.md) |
| Container engines | [Edgelet container engines](../container-engine.md) |
| DNS | [Edgelet DNS](../dns.md) |
| Workload labels/env | [Edgelet workload metadata](../workload-metadata.md) |
| Manifest YAML | [Edgelet manifest reference](../manifest-reference.md) |
| Model artifacts | [Edgelet model artifacts](../models.md) |
| Knowledge artifacts | [Edgelet Knowledge artifacts](../knowledge.md) |
| Crash / last-error inspect | [Troubleshoot Edgelet](../troubleshooting.md#microservice-crash--restart-loop) |
