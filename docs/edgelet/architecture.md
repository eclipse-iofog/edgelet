---
title: Edgelet architecture
description: "How Edgelet is built: the thin and fat binaries on Linux, its runtime modules, the EdgeletAPI, the Controller link and on-disk paths."
audience: operator
---

# Edgelet architecture

Edgelet is the node agent and container runtime of Eclipse ioFog. This page explains how the binary is laid out, which modules run inside the daemon, and how it talks to the Controller and to local clients. Read it before you install, debug or extend Edgelet.

## One daemon, three jobs

The Edgelet daemon does three things:

- It keeps the node in sync with the Controller: it fetches desired state and reports status.
- It runs workloads through a container engine (`edgelet`, `docker` or `podman`) behind one `ContainerEngine` interface.
- It serves the EdgeletAPI, the local HTTPS and WebSocket API that the `edgelet` CLI and microservices use.

On Linux all three engines are built into one binary. The `containerEngine` key in the configuration selects one at runtime. On macOS and Windows only `docker` and `podman` are available.

## Thin and fat binaries on Linux

A Linux release ships as two layers.

| Layer | Path | What it contains |
| --- | --- | --- |
| Thin | `/usr/local/bin/edgelet` | The downloaded binary, built with `CGO=0`. It embeds a zstd runtime bundle with `go:embed`, extracts it, runs every operator CLI command as an EdgeletAPI client, and prints `version` and help. |
| Fat | `/var/lib/edgelet/data/current/bin/edgelet` | The runtime binary, built with `CGO=1`. It runs the supervisor, the Controller client, the process manager, the EdgeletAPI server and in-process containerd (`--edgelet-containerd-child`). |

`edgelet daemon`, including the systemd unit, always starts the thin binary. With `containerEngine: edgelet`, the thin binary extracts the embedded bundle if needed and then `exec`s the fat binary with the same arguments. Operator commands such as `edgelet ms` and `edgelet deploy` run in the thin process and never need the bundle.

On macOS and Windows, Edgelet is a single binary that holds both the CLI and the daemon. It has no embedded bundle.

```mermaid
flowchart LR
  thin["/usr/local/bin/edgelet\n(thin)"]
  embed["go:embed\n*.tar.zst"]
  data["/var/lib/edgelet/data/hash/"]
  fat["data/current/bin/edgelet\n(fat)"]
  ctr["containerd in-process\n+ --edgelet-containerd-child"]

  thin --> embed
  thin -->|"CLI subcommands"| api["EdgeletAPI client"]
  thin -->|"edgelet daemon\n(engine=edgelet)"| extract["extract if needed"]
  extract --> data
  extract --> fat
  fat --> ctr
  thin -->|"edgelet daemon\n(docker/podman)"| ext["external engine\n(no extract)"]
```

### Bundle extraction

The thin binary extracts the bundle lazily. The first `edgelet daemon` run with `containerEngine: edgelet` after the thin binary changes (for example, after an upgrade) does the following:

1. Unpacks the new bundle to `/var/lib/edgelet/data/<hash>/`.
2. Verifies the fat `bin/edgelet` and the helper binaries.
3. Points the `data/current` symlink at the new tree and `data/previous` at the old one.
4. Removes every other hash directory, except the tree of the fat binary that is running.

With `containerEngine` set to `docker` or `podman`, the thin daemon doesn't extract the bundle. It connects to the host engine's socket and retries while the engine starts.

### Run the fat binary directly

For debugging, you can start the fat runtime without the thin binary:

```bash
/var/lib/edgelet/data/current/bin/edgelet daemon
```

Production nodes always start through the thin binary.

## Source layout

```text
.
├── cmd/edgelet/              # Thin entry (Linux): CLI, embedded bundle, daemon dispatch
│                             # Single-binary entry (macOS, Windows): CLI and daemon
├── cmd/edgelet-server/       # Fat entry (Linux only): daemon and containerd child, not on PATH
├── internal/
│   ├── auth/                 # JWT, TLS, EdgeletAPI PKI and token lifecycle
│   ├── buildmeta/            # Platform capabilities (HasEmbeddedEngine, AllowedEngines)
│   ├── config/               # YAML configuration load and save, SIGHUP reload
│   ├── edgeletapi/           # EdgeletAPI HTTP and WebSocket server (:54321)
│   ├── fieldagent/           # Controller client and sync
│   ├── modelmanager/         # Model artifact reconcile, async pull, prune
│   ├── modelpull/            # OCI and Hugging Face adapters, on-disk store
│   ├── processmanager/       # Container reconcile loop
│   ├── statusreporter/       # Status aggregation
│   ├── store/                # SQLite persistence
│   ├── supervisor/           # Root orchestrator: module start and stop order
│   └── volumemount/          # Secret and ConfigMap volume lifecycle
└── pkg/
    ├── containerd/           # In-process containerd service (edgelet engine)
    └── engine/
        ├── engine.go         # ContainerEngine interface
        ├── docker/           # Docker adapter (Linux, macOS, Windows)
        ├── podman/           # Podman adapter (Linux, macOS, Windows)
        └── edgelet/          # Embedded containerd adapter (Linux only)
```

The tree shows the main packages only. Every runtime module has its own page; see [Edgelet runtime modules](modules/README.md).

## Runtime modules

The supervisor starts the modules in a fixed order and stops them in reverse. The Controller client (`fieldagent`) and the process manager share state through the SQLite store.

```mermaid
graph TD
    thin["edgelet daemon\n(thin exec)"]
    main["fat edgelet daemon"]
    supervisor["Supervisor"]
    fieldagent["Field Agent"]
    processmanager["Process Manager"]
    engine["ContainerEngine<br/>(edgelet / docker / podman)"]
    embedded_containerd["Embedded containerd<br/>(edgelet engine only)"]
    edgeletapi["EdgeletAPI :54321"]
    store["SQLite Store"]
    config["Config"]

    thin --> main
    main --> supervisor
    supervisor --> store
    supervisor --> fieldagent
    supervisor --> embedded_containerd
    supervisor --> engine
    supervisor --> processmanager
    supervisor --> edgeletapi

    fieldagent --> store
    processmanager --> engine
    processmanager --> fieldagent
    engine --> embedded_containerd
    edgeletapi --> processmanager
    edgeletapi --> fieldagent
    edgeletapi --> store
```

The start order and a page per module are in [Edgelet runtime modules](modules/README.md).

## EdgeletAPI

The EdgeletAPI is the HTTPS and WebSocket API on the node. The `edgelet` CLI and microservices use it. It is a different API from the Controller's REST API.

| Item | Value |
| --- | --- |
| Port | `54321` (TLS) |
| Route prefix | `/v1/` |
| CLI bearer token | `/etc/edgelet/edgelet-api` |
| TLS trust anchor | `/etc/edgelet/edgeletapi-ca.crt` |
| Unix socket for the CLI | `/run/edgelet/edgelet.sock` |
| JWT `tokenUse` | `edgeletapi` |
| JWT `aud` | `edgelet://edgeletapi/v1` |

Route groups include `/v1/system/`, `/v1/ms/`, `/v1/deploy/`, `/v1/auth/` and `/v1/images/`. For transport, authentication and errors, see the [EdgeletAPI v1 guide](edgelet-api-v1.md). Every route and schema is in the [EdgeletAPI v1 OpenAPI specification](edgelet-api-v1-openapi.yaml).

## Controller link

The Controller client in Edgelet (`fieldagent`) talks to the Controller over HTTPS, on REST paths under `/api/v3/`. It polls for configuration changes, writes microservices, registries, volume mounts, models and RuntimeClasses to SQLite, and posts aggregated status back. Edgelet doesn't post host hardware or USB inventory.

```mermaid
sequenceDiagram
    participant Controller
    participant FieldAgent
    participant ProcessManager
    participant Engine as ContainerEngine

    Controller->>FieldAgent: GET /api/v3/.../changes
    FieldAgent->>Controller: GET microservice definitions
    FieldAgent->>ProcessManager: update desired state
    ProcessManager->>Engine: pull / create / start
    ProcessManager->>FieldAgent: status update
    FieldAgent->>Controller: PUT status
```

A microservice deploy follows this path: the Controller client sees a change, fetches the microservice definitions and hands the desired state to the process manager. The process manager pulls, creates and starts containers through the engine, and the status goes back to the Controller.

## Container engines by platform

| Platform | Allowed `containerEngine` | Default | Binary layout |
| --- | --- | --- | --- |
| Linux | `edgelet`, `docker`, `podman` | `edgelet` | Thin binary plus extracted fat bundle with `edgelet`; thin binary only with `docker` or `podman` |
| macOS, Windows | `docker`, `podman` | `docker` | Single binary |

For engine paths, CNI and RuntimeClass shims, see [Container engines](container-engine.md).

## DNS on the embedded engine

On Linux with `containerEngine: edgelet`, Edgelet runs an authoritative DNS server on the bridge gateway for names under `svc.bridge.local`. Edgelet itself answers as `edgelet.default.svc.bridge.local`. See [Edgelet DNS](dns.md).

## Files and directories

| Path | Purpose |
| --- | --- |
| `/etc/edgelet/config.yaml` | Active configuration |
| `/etc/edgelet/edgelet-api` | EdgeletAPI bearer token for the CLI, created on first start |
| `/etc/edgelet/edgeletapi-*.crt`, `/etc/edgelet/edgeletapi-*.key` | EdgeletAPI TLS keys and certificates |
| `/var/lib/edgelet/` | Data: volume mounts, SQLite, persistent `VOLUME` trees (`volumes/data/`, `volumes/shared/`) |
| `/var/lib/edgelet/data/<hash>/` | Extracted bundle: fat `bin/edgelet`, shim, crun, CNI plugins, pause image. Only the `current` and `previous` trees are kept after an extract. |
| `/var/lib/edgelet/data/current` | Symlink to the active bundle |
| `/var/lib/edgelet/data/previous` | Symlink to the previous bundle, kept for rollback |
| `/var/lib/edgelet-containerd/` | containerd state (edgelet engine) |
| `/var/run/edgelet/` | Runtime sockets and PID files |
| `/var/log/edgelet/` | Rotated daemon logs |

SQLite holds the cached microservices, registries, volume mount records and the persistent-volume ledger. Migrations run on startup and are safe to repeat. The schema version in this release is 5. For backup, restore and upgrades, see [Edgelet persistence](persistence.md).

## Release upgrades

A fleet upgrade changes two layers. The install script replaces the thin binary; the daemon then extracts the new bundle.

```mermaid
flowchart TB
  pot["Controller changeVersion"]
  fa["Controller client\nReleaseManager"]
  inst["/usr/share/edgelet/install.sh\n--upgrade | --rollback"]
  thin["/usr/local/bin/edgelet\n(thin OTA)"]
  daemon["edgelet daemon"]
  fat["/var/lib/edgelet/data/current\n(fat embed hash)"]

  pot --> fa
  fa -->|"detached sh install.sh"| inst
  inst --> thin
  thin --> daemon
  daemon -->|"new embed hash"| fat
```

| Layer | Owner | State on disk |
| --- | --- | --- |
| Thin binary | `install.sh` | `/var/backups/edgelet/install-receipt`, `previous-release`, `cache/` |
| Fat bundle | Daemon extract | `data/current` and `data/previous` symlinks |

When the Controller asks for a new version, the Controller client runs `/usr/share/edgelet/install.sh --upgrade` (or `--rollback`) as a detached process. The heartbeat reports `readyToUpgrade` and `readyToRollback` when the install script and the receipt allow it. A node that runs Edgelet as a container (`EDGELET_DAEMON=container`) upgrades by image tag only. See [Install Edgelet](installation.md).
