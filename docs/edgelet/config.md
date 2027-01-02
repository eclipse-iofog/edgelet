---
title: Edgelet configuration reference
description: Every key in Edgelet's config.yaml, how profiles work, how to change settings with the CLI or API, and what the Controller can push.
audience: operator
---

# Edgelet configuration reference

This page lists the settings in `/etc/edgelet/config.yaml` and explains how to change them. The file configures the daemon: the Controller connection, the container engine, limits, logging, GPS and Edge Guard. Deploy manifests (`ControlPlane`, `Microservice` and the other kinds) are a different thing; see the [Edgelet manifest reference](manifest-reference.md). The paths on macOS and Windows are in [Install Edgelet](installation.md#install-paths).

You can also read and change the configuration with `GET` and `PATCH /v1/system/config` (see the [EdgeletAPI v1 guide](edgelet-api-v1.md)) or with the [edgelet config](../cli/generated/edgelet_config.md) command.

## File layout

```yaml
currentProfile: production   # active profile name
profiles:
  production:                  # flat string key/value map
    controllerUrl: "https://controller.example.com/api/v3/"
    containerEngine: edgelet
    # ...
  development:
    devMode: "on"
    # ...
```

| Concept | Behavior |
|---------|----------|
| Profiles | Named property sets; only `currentProfile` is active at runtime. |
| Property types | Stored as strings in YAML; parsed to numbers/bools on load. |
| Booleans in YAML | `on` / `off` or `true` / `false`, with or without quotes (for example `watchdogEnabled`, `devMode`, `secureMode`). Edgelet saves `"on"` / `"off"`. CLI/API use JSON booleans where applicable. |
| First install | Sample from packaging or `edgelet init-config` (does not overwrite existing file). |

## How settings are changed

| Channel | When to use |
|---------|-------------|
| Edit YAML + reload | Bulk or GitOps-style changes; `edgelet system reload` or `POST /v1/system/reload` (SIGHUP-style). Invalid changes are rejected and do not corrupt on-disk YAML. |
| `edgelet config …` | Same keys as `PATCH /v1/system/config`; persists to active profile and triggers in-process reload when successful. |
| `edgelet config switch <profile>` | Sets `currentProfile` only (`POST /v1/system/config/switch`). |
| `edgelet config cert …` | Installs Controller CA PEM (path written to `controllerCert`). |
| Controller fleet config | After provision, when `getChanges` includes `config`: Controller pushes a snapshot; Edgelet applies diff-only keys (see below). |

Credentials (`iofogUuid`, agent private key) live in SQLite, not in editable config. Proxy / SSH tunnel settings come from Controller on `config` / tunnel changes: not from `config.yaml`.

## Controller sync (provisioned agent)

Edgelet talks to the Controller at `{controllerUrl}`, on the `/api/v3/agent/...` routes.

```mermaid
sequenceDiagram
  participant C as Controller
  participant FA as Field agent
  participant Disk as config.yaml

  Note over FA: start, local change or provisioning
  FA->>C: GET /agent/config/changes
  C->>FA: config=false
  FA->>C: PATCH /agent/config (subset of local values)
  Note over C: config changed on the Controller
  C->>FA: getChanges config=true
  FA->>C: GET /agent/config
  FA->>Disk: apply keys that differ from local
```

| Phase | Edgelet behavior |
|-------|------------------|
| First provisioning | Edgelet posts its local config to the Controller (`PATCH /api/v3/agent/config`), whatever the `config` change flag says. The Controller does not know the values of this node yet, such as its engine URL. Provisioning after a deprovision counts as the first one. |
| Start, local change, provisioning as the same agent without a deprovision | Edgelet reads the change flags (`GET /api/v3/agent/config/changes`). Without a `config` flag it posts its local config. With the flag it does not post, and applies the Controller config at the next poll. |
| Poll, also the first one after a start | On `config` change flag: `GET /api/v3/agent/config`, map Controller JSON keys to local short codes, apply only changed values (`FilterChangedConfigKeys`), persist YAML, reload modules. |
| GPS position | Edgelet sends a new position with `PATCH /api/v3/agent/config/gps`, and tries again at the next poll when that fails. See [GPS module](modules/gps.md#controller-sync). |

Pull (Controller → Edgelet): keys Edgelet understands when present on `GET config`:

`diskLimit`, `diskDirectory`, `memoryLimit`, `cpuLimit`, `controllerUrl`, `controllerCert`, `containerEngineUrl`, `containerEngine`, `networkInterface`, `logLimit`, `logDirectory`, `logFileCount`, `logLevel`, `statusFrequency`, `changeFrequency`, `watchdogEnabled`, `edgeGuardFrequency`, `gpsMode`, `gpsDevice`, `gpsScanFrequency`, `latitude` and `longitude` (only with `gpsMode` `manual` or `off`), `arch`, `secureMode`, `pruningFrequency`, `availableDiskThreshold`, `upgradeScanFrequency`, `devMode`, `timeZone`.

Push (Edgelet → Controller): subset sent on `PATCH /api/v3/agent/config` (`postFogConfig`):

`networkInterface`, `containerEngineUrl`, `diskLimit`, `diskDirectory`, `memoryLimit`, `cpuLimit`, `logLimit`, `logDirectory`, `logFileCount`, `statusFrequency`, `changeFrequency`, `watchdogEnabled`, `edgeGuardFrequency`, `gpsDevice`, `gpsScanFrequency`, `gpsMode`, `latitude`, `longitude`, `logLevel`, `availableDiskThreshold`, `pruningFrequency`, `upgradeScanFrequency`.

Not uploaded on that PATCH (remain local unless Operator changes them on Controller UI/API and Edgelet pulls them): for example `controllerUrl`, `controllerCert`, `containerEngine`, `arch`, `secureMode`, `devMode`, `timeZone`.

Conflict rule: After provision, Controller pull can overwrite local values for any mapped pull key. Set `controllerUrl` locally before provision, or manage those fields on Controller if the fleet owns them. When a value changed on both sides before Edgelet could reach the Controller, for example while Edgelet was stopped, the Controller config wins for all pull keys, also for keys that only changed locally. Latitude and longitude are not pulled.

## Parameter reference

Columns:

| Col | Meaning |
|-----|---------|
| YAML key | Name in `profiles.<name>` |
| CLI / API | `edgelet config` long flag; `GET/PATCH /v1/system/config` JSON field (API may use suffixed names) |
| Ctrl pull | Applied from Controller `GET config` when value differs |
| Ctrl push | Sent on agent `PATCH config` during init / post |
| Default | Built-in when omitted (see loader) |

### Controller connectivity

| YAML key | CLI / API | Ctrl pull | Ctrl push | Default | Description |
|----------|-----------|-----------|-----------|---------|-------------|
| `controllerUrl` | `--controller-url` / `controllerUrl` | Yes | No | `http://localhost:54421/api/v3/` | Base URL for `/api/v3/agent/...`. Must match TLS/trust. Not auto-set by ControlPlane deploy ([Run a Controller on an Edgelet node](control-plane.md)). |
| `controllerCert` | `--controller-cert` / `controllerCert` | Yes | No | `/etc/edgelet/cert.crt`; Windows: `%ProgramData%\Edgelet\config\cert.crt` | Path to PEM CA for Controller HTTPS. Install via `edgelet config cert` or provision flow. Empty allowed for some lab setups. |
| `controllerRequestTimeoutSeconds` | None | No | No | `30` | HTTP timeout for Controller API requests (5–300). YAML / manual edit only. |
| `controllerPingTimeoutSeconds` | None | No | No | `60` | Ping worker timeout (5–300). YAML / manual edit only. |

### Container runtime

| YAML key | CLI / API | Ctrl pull | Ctrl push | Default | Description |
|----------|-----------|-----------|-----------|---------|-------------|
| `containerEngine` | `--container-engine` / `containerEngine` | Yes | No | `edgelet` (linux), platform-specific on desktop | `edgelet`, `docker`, or `podman`. Cold change requires service restart (`pendingRestart`). See [Change the container engine](container-engine-lifecycle.md). |
| `containerEngineUrl` | `--container-engine-url` / `containerEngineUrl` | Yes | Yes | `unix:///run/edgelet/containerd.sock` | Engine socket/URL (`tcp://` or `unix://`). Fixed when `containerEngine=edgelet`. Required for podman when engine is podman. |

### Resource limits (agent stack)

| YAML key | CLI / API | Ctrl pull | Ctrl push | Default | Description |
|----------|-----------|-----------|-----------|---------|-------------|
| `diskLimit` | `--disk-limit-gib` / `diskLimitGiB` | Yes | Yes | `10` | Max disk use for agent data (GiB). 0.5 – platform max. |
| `diskDirectory` | `--disk-directory` / `diskDirectory` | Yes | Yes | `/var/lib/edgelet/` | SQLite, volumes, models, bundles. See [Edgelet persistence](persistence.md). |
| `memoryLimit` | `--memory-limit-mib` / `memoryLimitMiB` | Yes | Yes | `4096` | Memory alarm threshold (MiB). 128 – 1048576. |
| `cpuLimit` | `--cpu-limit-percent` / `cpuLimitPercent` | Yes | Yes | `80` | CPU alarm for Edgelet stack: 5–400 (100 ≈ one logical CPU). |
| `availableDiskThreshold` | `--available-disk-threshold` / `availableDiskThreshold` | Yes | Yes | `20` | Free-disk threshold (GiB) for status/alerts. |

### Logging

| YAML key | CLI / API | Ctrl pull | Ctrl push | Default | Description |
|----------|-----------|-----------|-----------|---------|-------------|
| `logDirectory` | `--log-directory` / `logDirectory` | Yes | Yes | `/var/log/edgelet/` | Agent log files. Legacy alias `logDiskDirectory` accepted on load. |
| `logLimit` | `--log-limit-gib` / `logLimitGiB` | Yes | Yes | `10` | Max log disk (GiB). Legacy alias `logDiskLimit`. |
| `logFileCount` | `--log-file-count` / `logFileCount` | Yes | Yes | `10` | Rotated files (1–100). |
| `logLevel` | `--log-level` / `logLevel` | Yes | Yes | `INFO` | `DEBUG`, `INFO`, `WARN`, `ERROR`, `FATAL`, `OFF`. |
| `logReconcileCycleEveryNTicks` | None | No | No | `60` | Log `reconcile.cycle` at INFO every N monitor ticks when idle. YAML only. |

### Polling and maintenance

| YAML key | CLI / API | Ctrl pull | Ctrl push | Default | Description |
|----------|-----------|-----------|-----------|---------|-------------|
| `statusFrequency` | `--status-frequency-seconds` / `statusFrequencySeconds` | Yes | Yes | `10` | Interval (seconds) for status POST to Controller. Must be ≥ 1. |
| `changeFrequency` | `--change-frequency-seconds` / `changeFrequencySeconds` | Yes | Yes | `20` | Interval for `getChanges` poll. Must be ≥ 1. |
| `upgradeScanFrequency` | `--upgrade-scan-frequency` / `upgradeScanFrequency` | Yes | Yes | `24` | OTA / version scan interval (hours). |
| `pruningFrequency` | `--pruning-frequency` / `pruningFrequency` | Yes | Yes | `0` | Hours between image + unused local model prune cycles (`0` = off). Does not delete persistent VOLUME data ([Edgelet volumes](volumes.md)). |
| `watchdogEnabled` | `--watchdog-enabled` / `watchdogEnabled` | Yes | Yes | `off` | Orphan container cleanup; local model watchdog. See [Edgelet workload continuity](workload-continuity.md). |

### Network and identity

| YAML key | CLI / API | Ctrl pull | Ctrl push | Default | Description |
|----------|-----------|-----------|-----------|---------|-------------|
| `networkInterface` | `--network-interface` / `networkInterface` | Yes | Yes | `dynamic` | Host interface for status/IP, or `dynamic` / concrete name. Validated against Controller URL when patched via API. |
| `arch` | `--arch` / `arch` | Yes | No | `auto` | Fog type: `auto`, `amd64`, `arm64`, `arm`, `riscv64`. Maps to Controller arch id for image selection. |
| `namespace` | None | No | No | `default` | Local default namespace label context. YAML only (not in Controller config sync). |
| `timeZone` | `--timezone` / `timezone` | Yes | No | `Etc/UTC` (also when empty in the file) | Agent timezone string. |

### Security and modes

| YAML key | CLI / API | Ctrl pull | Ctrl push | Default | Description |
|----------|-----------|-----------|-----------|---------|-------------|
| `secureMode` | `--secure-mode` / `secureMode` | Yes | No | `off` | Hardened TLS/verification behavior when on. |
| `devMode` | `--dev-mode` / `devMode` | Yes | No | `off` | Developer diagnostics. |
| `edgeGuardFrequency` | `--edge-guard-frequency` / `edgeGuardFrequency` | Yes | Yes | `0` | Hardware attestation interval (seconds); `0` disables. On an unprovisioned node, the value is kept and the checks start with the provisioning. [Edge Guard hardware attestation](edgeguard.md). |

### GPS

| YAML key | CLI / API | Ctrl pull | Ctrl push | Default | Description |
|----------|-----------|-----------|-----------|---------|-------------|
| `gpsMode` | `--gps-mode` / `gpsMode` | Yes | Yes | `auto` | `auto`, `dynamic`, `manual`, `off`. |
| `gpsDevice` | `--gps-device` / `gpsDevice` | Yes | Yes | `/dev/ttyUSB0` | Serial device for dynamic GPS. On a node with several USB serial devices, give the receiver a fixed name with a udev rule. |
| `gpsScanFrequency` | `--gps-scan-frequency` / `gpsScanFrequency` | Yes | Yes | `60` | Scan interval (seconds). With `0`, a GPS device is not read. |
| `gpsCoordinates` | `--gps-coordinates` / `gpsCoordinates` | Yes* | Yes* | `0,0` | `lat,lon` string, for `manual` mode. `POST /v1/system/gps` sets manual coordinates and persists here. In `auto` and `dynamic` mode, Edgelet uses the position that it finds and doesn't write it here. |

\*As `latitude` and `longitude`. Edgelet takes them from the Controller only in the modes `manual` and `off`, and doesn't send `0,0` except in `manual` mode.

### Container security

Both keys apply to the embedded engine (`edgelet`) only, and need a restart of the service. Microservices that already run keep what they have until they are created again. See [Edgelet container security](container-security.md).

| YAML key | CLI / API | Ctrl pull | Ctrl push | Default | Description |
|----------|-----------|-----------|-----------|---------|-------------|
| `seccompDefault` | None | No | No | `"on"` | `on` or `off`: filter the system calls of microservices that are not privileged. YAML only. |
| `selinux` | None | No | No | `"off"` | `on` or `off`: give every microservice an SELinux label of its own. Run `edgelet selinux install` first. The daemon does not start with `on` on a host without SELinux. YAML only. |

### Shutdown and control-plane stop

| YAML key | CLI / API | Ctrl pull | Ctrl push | Default | Description |
|----------|-----------|-----------|-----------|---------|-------------|
| `shutdownPolicy` | None | No | No | `leave-running` | `leave-running` or `drain-all`: whether a stop of the service stops microservices. A host shutdown stops them in both cases with the embedded engine. [Edgelet workload continuity](workload-continuity.md). YAML only. |
| `shutdownGracePeriodSeconds` | None | No | No | `90` | Grace for stop/drain paths (5–600). YAML only. |

## Derived intervals (not in config.yaml)

These are computed at load time: no YAML keys:

| Internal setting | Typical value | Role |
|------------------|---------------|------|
| Status report / monitor tick | 5s | Process manager baseline |
| Ping Controller | 30s | Connectivity |
| Registry monitor | 60s | Registry health |
| Healthcheck interval | 30s | Embedded engine healthchecks |
| Reconcile full compare | 5 min; 60s with Docker or Podman | Spec/env drift sweep ([Process manager module](modules/processmanager.md)) |

Do not confuse with `statusFrequency` / `changeFrequency`: those are operator-tunable Controller poll intervals.

## CLI and API quick reference

```bash
# View effective config (daemon must be running)
edgelet system status -o json    # includes runtime snapshot
# API equivalent: GET /v1/system/config (admin RBAC)

edgelet config --controller-url https://controller.example.com/api/v3/ --change-frequency-seconds 15
edgelet config switch production
edgelet config cert "$(base64 -w0 < ca.pem)"   # platform-specific base64 flags
edgelet system reload
```

`PATCH /v1/system/config` body:

```json
{ "set": { "logLevel": "DEBUG", "changeFrequencySeconds": 15 } }
```

Unsupported keys in `set` return 400 with no partial persist. `containerEngine` change may return `"pendingRestart": true`.

OpenAPI `ConfigView` in [EdgeletAPI v1 OpenAPI specification](edgelet-api-v1-openapi.yaml) is a subset; `GET /v1/system/config` returns the full operator view (GPS, disk paths, frequencies, etc.).

## Removed and forbidden keys

| Key | Status |
|-----|--------|
| `deviceScanFrequency` / CLI `sd` | Removed: rejected by `SetConfig` and ignored on Controller pull filter. |
| Legacy `dockerUrl`, `dockerPruningFrequency`, `isolatedDockerContainer` | Removed: use `containerEngineUrl`, `pruningFrequency`, `watchdogEnabled`. |

## What is not agent config.yaml

| Item | Where it lives |
|------|----------------|
| ControlPlane / Microservice / Registry / Model / Knowledge / RuntimeClass | Deploy manifests: [Edgelet manifest reference](manifest-reference.md) |
| Controller microservice desired state | Controller REST + SQLite cache after provision |
| Proxy / tunnel | Controller `getChanges` + proxy worker ([SSH proxy module](modules/proxy.md)) |
| Edge Guard signature baseline | SQLite + `/etc/edgelet/agent-{uuid}.jwt` |
| Local EdgeletAPI admin token | `/etc/edgelet/edgelet-api` |

## Validation and reload

- Full config validated on load (`ValidateConfig`): limits, engine/url pairing, GPS format, shutdown policy, log level, etc.
- Failed `PATCH /v1/system/config` or CLI update does not write invalid YAML.
- Successful updates persist to the active profile and invoke the supervisor reload callback (Controller client refresh, engine URL reconnect, DNS, logging).
- `containerEngine` family change: quiesce + `edgelet.service` restart required, see [Change the container engine](container-engine-lifecycle.md).

## Sample minimal production profile

See packaging sample `edgelet-config.yaml.sample` (install) and [Deploy Edgelet in production](deployment.md) for paths. Example:

```yaml
currentProfile: production
profiles:
  production:
    controllerUrl: "https://controller.example.com/api/v3/"
    controllerCert: "/etc/edgelet/cert.crt"
    containerEngine: edgelet
    containerEngineUrl: unix:///run/edgelet/containerd.sock
    diskDirectory: /var/lib/edgelet/
    logDirectory: /var/log/edgelet/
    logLevel: INFO
    statusFrequency: "10"
    changeFrequency: "20"
    watchdogEnabled: "off"
    shutdownPolicy: leave-running
```

After local ControlPlane deploy, set `controllerUrl` to the Controller API endpoint the agent should use, then provision ([Run a Controller on an Edgelet node](control-plane.md#roll-out-a-controller-on-the-node)).
