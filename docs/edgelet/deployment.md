---
title: Deploy Edgelet in production
description: "Production layout for Edgelet on Linux, macOS and Windows: install scripts, engines, prerequisites, orchestrator rules, provisioning and the container image."
audience: operator
---

<!-- docs-lint-disable-file N1: Edgelet images are published to two registries; this page names both. -->

# Deploy Edgelet in production

This page describes how Edgelet is laid out on a production node and what an orchestrator must do to install and provision it. For the install steps, upgrades, rollbacks and upgrade readiness, see [Install Edgelet](installation.md).

## Install script distribution

`install.sh` and `uninstall.sh` are self-contained scripts. Online install, airgap staging, and GitHub Releases need only those scripts plus the platform binary (or `install.sh --bin-path=…`). No co-located helper directories (`scripts/lib/`, `packaging/init/`, or similar) are required beside the scripts.

After install on linux, `/usr/share/edgelet/` holds:

| Path | Role |
|------|------|
| `install.sh`, `uninstall.sh` | Copies used for upgrades and rollbacks |
| `edgelet-config.yaml.sample` | Default config template |
| `edgelet-controller-ca.crt.sample` | Lab bootstrap CA sample |

Init units and `edgelet-shutdown` are written directly to system paths (`/etc/systemd/system/`, `/usr/libexec/edgelet/`, etc.) at install time: not stored under `/usr/share/edgelet/lib/` or `/usr/share/edgelet/init/`.

## Platforms

| Platform | Binary | Embedded engine | `containerEngine` | Default engine |
|----------|--------|-----------------|-------------------|----------------|
| Linux | Thin binary (about 30 MB) with the fat runtime embedded (zstd) | Yes | `edgelet`, `docker`, `podman` | `edgelet` |
| macOS | Single binary | No | `docker`, `podman` | `docker` |
| Windows | Single `.exe` | No | `docker`, `podman` | `docker` |

On Linux, `/usr/local/bin/edgelet` (thin) extracts the bundle when needed and runs `/var/lib/edgelet/data/current/bin/edgelet` (fat). See [Edgelet architecture](architecture.md#thin-and-fat-binaries-on-linux).

## Prerequisites

| Platform | Requirements |
|----------|----------------|
| linux | Root/sudo; Ubuntu 20.04+, RHEL 8+, Debian 11+ (or equivalent); network to Controller for online install |
| darwin | Admin for `/usr/local/bin`; Docker or Podman for `containerEngine` |
| windows | Admin; Docker or Podman |
| edgelet engine (linux) | No external container runtime |
| docker / podman | Docker 26.10+ or Podman 3.0+ on host |

<!-- TODO(verify): Docker has no 26.10 release. Confirm the minimum Docker version. -->

## potctl / iofogctl contract

Orchestrators must not pass provision keys to `install.sh`.

1. SSH to the edge host.
2. Online: run `install.sh` on the remote (see [Install Edgelet](installation.md)).
3. Airgap: verify `SHA256SUMS` on the orchestrator → SCP binary → `install.sh --airgap --bin-path=…`.
4. Provision: SSH `edgelet provision <key>` (and `edgelet config …` as needed).

To run a Controller on the node itself, create the node in the Controller with `isSystem: true`, so that Edgelet can register the Controller microservice after provisioning. See [Run a Controller on an Edgelet node](control-plane.md).

## Daemon and systemd

Production Linux nodes use the thin binary as the service entry point:

```bash
edgelet daemon          # extract fat bundle if needed → exec runtime
systemctl start edgelet # ExecStart=/usr/local/bin/edgelet daemon
```

Unit templates: `packaging/init/systemd/edgelet.service`. Init matrix: [Edgelet init systems](init-systems.md).

For docker or podman, systemd installs a drop-in `After=docker.service` (or podman). The daemon retries socket connection with backoff before staying in WARNING.

### Embedded runtime layout (`containerEngine: edgelet`)

| Path | Role |
|------|------|
| `/var/lib/edgelet/data/<hash>/` | Content-addressed fat bundle extract |
| `data/current` | Symlink to active hash |
| `data/previous` | Last `current` before rotation (manual / coordinated rollback). Older hash directories are pruned after a successful extract |

Operator CLI (`edgelet ms`, `edgelet deploy`, …) runs in the thin process and does not trigger extract.

Thin-binary and fat-bundle OTA: [Install Edgelet](installation.md#fat-runtime-extraction). Workload impact: [Edgelet workload continuity](workload-continuity.md).

## Runtime engine selection

```yaml
# /etc/edgelet/config.yaml
currentProfile: production
profiles:
  production:
    containerEngine: edgelet   # linux default
    containerEngineUrl: unix:///run/edgelet/containerd.sock
    pruningFrequency: 24       # hours between image + unused-local-model prune cycles (not persistent VOLUME data)
    watchdogEnabled: true      # orphan container cleanup; also disables local models
    arch: auto
    upgradeScanFrequency: 24   # hours between OTA readiness scans
```

| `containerEngine` | Linux extract? | Host requirement |
|-------------------|----------------|------------------|
| edgelet | Yes (first daemon start) | None |
| `docker` | No | Docker socket |
| `podman` | No | Podman socket |

Verify:

```bash
edgelet --version
edgelet system version -o json | jq '{embeddedEngine, allowedEngines, containerEngine}'
```

Engine details: [Edgelet container engines](container-engine.md).

## EdgeletAPI PKI

Daemon creates `/etc/edgelet/edgelet-api` and TLS material on first start. CLI uses bearer token + `edgeletapi-ca.crt`.

## Provisioning

```bash
edgelet provision <provisioning-key>
edgelet system status
edgelet deprovision
```

## Container image (linux)

| Item | Value |
|------|--------|
| Image | `ghcr.io/eclipse-iofog/edgelet:<tag>` (multi-arch manifest) |
| Second publisher | `ghcr.io/datasance/edgelet:<tag>` (same manifest, other registry) |
| Dockerfile | Root `Dockerfile` (scratch + CA certs layer) |
| Entrypoint | `edgelet daemon` |
| Env | `EDGELET_DAEMON=container` |
| Volumes | `/var/lib/edgelet`, `/etc/edgelet` (optional override) |
| OTA | Orchestrator replaces image tag (not `install.sh`) |

Integration tests use the local tag `edgelet:local` (`EDGELET_IMAGE=edgelet:local` in nested-docker smokes).

## Node architecture types

When it provisions, Edgelet reports its architecture as a numeric type (`provision.type`):

| ID | Architecture |
|----|--------------|
| 1 | amd64 |
| 2 | arm64 |
| 3 | riscv64 |
| 4 | arm (32-bit) |

Config `arch` values: `auto`, `amd64`, `arm64`, `arm`, `riscv64`.

## Related pages

- [Install Edgelet](installation.md): install.sh, OTA, readiness, upgrade/rollback
- [Edgelet architecture](architecture.md): thin/fat model
- [Edgelet container engines](container-engine.md): engine matrix
- [Troubleshoot Edgelet](troubleshooting.md): service teardown
- [packaging/PACKAGING-STRUCTURE.md](../../packaging/PACKAGING-STRUCTURE.md)
