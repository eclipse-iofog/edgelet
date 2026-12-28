---
title: Install Edgelet
description: Install Edgelet with install.sh on Linux, macOS or Windows, upgrade and roll back in place, and see how Controller-driven upgrades work.
audience: operator
---

<!-- docs-lint-disable-file N1: Edgelet releases are published from two repositories; this page names both. -->

# Install Edgelet

This page shows how to install Edgelet with `install.sh`, how to upgrade and roll back a node, and how the Controller drives upgrades across a fleet. It is for operators who install and maintain nodes.

Releases ship as plain binaries. There are no `.tar.gz` bundles and no DEB or RPM packages. For production layout, engine choice and provisioning, see [Deploy Edgelet in production](deployment.md).

## Platforms at a glance

| Platform | What you install | Default `containerEngine` | Upgrades through `install.sh` |
| --- | --- | --- | --- |
| Linux | Thin binary with the fat runtime embedded (zstd) | `edgelet` | Yes, by hand or driven by the Controller |
| macOS | Single binary | `docker` | No. Replace the binary by hand. |
| Windows | Single `.exe` | `docker` | No. The version handler doesn't support Windows. |

On Linux an upgrade changes two layers:

| Layer | Changed by | State on disk |
| --- | --- | --- |
| 1. Thin binary | `install.sh --upgrade` or `--rollback` | Receipts and cache in `/var/backups/edgelet/` |
| 2. Fat runtime | `edgelet daemon`, which extracts a bundle with a new embed hash | `/var/lib/edgelet/data/current` and `data/previous` |

The [Edgelet architecture](architecture.md#release-upgrades) page has a diagram of both layers.

> **Warning:** On a native Linux install, upgrade only through `install.sh`. Don't use `iofog-agentvc.jar`, apt, dnf or yum packages, or any other path that skips `install.sh`.

## Prerequisites

| Case | Requirements |
| --- | --- |
| Linux | Root or sudo. Ubuntu 20.04 or later, RHEL 8 or later, Debian 11 or later, or an equivalent. Network access for an online install. |
| macOS | Admin rights for `/usr/local/bin`. Docker or Podman. |
| Windows | Admin rights. Docker or Podman. |
| `containerEngine: edgelet` (Linux) | No container runtime on the host. Edgelet brings its own. |
| `containerEngine: docker` or `podman` | Docker 27.3 or later, or Podman 3.0 or later. Edgelet uses Docker API version 1.47, which Docker 27.3 introduced. |

On Linux, `install.sh` detects the init system: systemd, procd (OpenWrt), OpenRC, SysV, upstart, s6 or runit. The unit templates are in `packaging/init/`. See [Edgelet init systems](init-systems.md).

## Release artifacts

Each release tag on GitHub publishes the following files:

| OS and architecture | Binary |
| --- | --- |
| Linux `amd64`, `arm64`, `arm`, `riscv64` | `edgelet-linux-<arch>` |
| macOS `amd64`, `arm64` | `edgelet-darwin-<arch>` |
| Windows `amd64` | `edgelet-windows-amd64.exe` |

Every release also has `SHA256SUMS`, `edgelet-config.yaml.sample`, `edgelet-controller-ca.crt.sample`, `install.sh`, `uninstall.sh`, `LICENSE-3RD-PARTY.md`, and an SBOM per binary (`edgelet-<os>-<arch>[.exe].cdx.json` and `.spdx.json`). The SBOM for the source tree is [SBOM.md](../../SBOM.md).

Binaries are published from two repositories:

| Publisher | Download URL |
| --- | --- |
| Eclipse ioFog | `https://github.com/eclipse-iofog/edgelet/releases/download/<tag>/edgelet-<os>-<arch>[.exe]` |
| Datasance | `https://github.com/Datasance/edgelet/releases/download/<tag>/edgelet-<os>-<arch>[.exe]` |

Both publish the same tags and artifacts. Each release's `install.sh` downloads from the repository that published it. To download from another repository, set `EDGELET_GITHUB_REPO`.

### Container images

Each release also has a multi-arch Linux image for `amd64`, `arm64`, `arm` and `riscv64`:

| Publisher | Image |
| --- | --- |
| Eclipse ioFog | `ghcr.io/eclipse-iofog/edgelet:<version>` |
| Datasance | `ghcr.io/datasance/edgelet:<version>` |

The image tag is the release tag without the leading `v`. See [Deploy Edgelet in production](deployment.md#container-image-linux) for how to run the image.

### Build the binaries yourself

To build the release binaries yourself, run `make release-binaries VERSION=<tag>`. The output goes to `dist/`.

The fat runtime in the Linux bundle is statically linked by default (`STATIC_BUILD=true`), so one binary runs on glibc and musl systems such as Alpine and OpenWrt. CI runs `scripts/check-embed-static.sh` after packaging to confirm it.

## Install paths

| Purpose | Linux | macOS | Windows |
| --- | --- | --- | --- |
| Binary | `/usr/local/bin/edgelet` | `/usr/local/bin/edgelet` | `%ProgramFiles%\Edgelet\edgelet.exe` |
| Configuration | `/etc/edgelet/config.yaml` | `/etc/edgelet/config.yaml` | `%ProgramData%\Edgelet\config\config.yaml` |
| Controller CA | `/etc/edgelet/cert.crt` | `/etc/edgelet/cert.crt` | `%ProgramData%\Edgelet\config\cert.crt` when `config.yaml` doesn't set `controllerCert` |
| Data | `/var/lib/edgelet/` | `/var/lib/edgelet/` | `%ProgramData%\Edgelet\data\` |
| Runtime | `/run/edgelet/` | `/var/run/edgelet/` | `%ProgramData%\Edgelet\run\` |
| Logs | `/var/log/edgelet/` | `/var/log/edgelet/` | `%ProgramData%\Edgelet\log\` |
| Scripts | `/usr/share/edgelet/` | `/usr/local/share/edgelet/` | `%ProgramData%\Edgelet\scripts\` |
| Upgrade state | `/var/backups/edgelet/` | None | None |

## Install a node

### Install online on Linux

```bash
curl -fsSL https://github.com/eclipse-iofog/edgelet/releases/download/v{{EDGELET_VERSION}}/install.sh -o install.sh
chmod +x install.sh
sudo ./install.sh --version=v{{EDGELET_VERSION}}
```

Without `--version`, or with `--version=latest`, the script asks GitHub for the latest release and installs that.

To install from the other publisher, download `install.sh` from that repository's release instead. The script then defaults to that repository.

### Install a local build

From a clone, for development or CI:

```bash
sudo ./install.sh --bin-path=build/edgelet-linux-amd64 --version=dev
```

### Install without network access

On a connected machine, download the binary and `SHA256SUMS`, and check the binary against it. Copy both to the node, then run:

```bash
sudo ./install.sh \
  --airgap \
  --bin-path=/tmp/edgelet-linux-arm64 \
  --expected-sha256=<sha256-from-SHA256SUMS> \
  --version=v{{EDGELET_VERSION}}
```

Instead of `--expected-sha256`, you can pass `--checksum-path=SHA256SUMS`. The binary must have the file name from that list.

### Set up the configuration

If `/etc/edgelet/config.yaml` doesn't exist, `install.sh` copies in the sample from the package or from `/usr/share/edgelet/edgelet-config.yaml.sample`. You can also create it yourself:

```bash
sudo edgelet init-config
```

`init-config` never overwrites an existing file, so it is safe to run again. Every key is listed in the [Edgelet configuration reference](config.md).

`install.sh` doesn't install a Controller CA (`/etc/edgelet/cert.crt`). For a lab node, add `--with-sample-ca`. In production, `edgelet provision` or `edgelet config cert` sets it.

### Install flags

| Flag | Purpose |
| --- | --- |
| `--version=` | Release tag. Default: `latest` when the script downloads. |
| `--arch=` | Override the detected architecture: `amd64`, `arm64`, `arm` or `riscv64`. |
| `--bin-path=` | Use a local binary (development, offline, CI). |
| `--airgap` | Install offline. Needs `--bin-path`. |
| `--expected-sha256=` | SHA-256 the binary must match. |
| `--checksum-path=` | `SHA256SUMS` file to check the binary against. A download is checked against the file of its release without this flag. |
| `--upgrade`, `--rollback` | Replace the thin binary in place. |
| `--drain` | Stop microservices before an upgrade or rollback (embedded engine). |
| `--force-config` | Replace the configuration with the sample. This overwrites your settings. |
| `--with-sample-ca` | Copy the sample Controller CA if `cert.crt` is missing. |
| `--container-engine=` | `edgelet`, `docker` or `podman`. Without it, an installed node keeps its engine, and a new Linux node gets `edgelet`. |

The script also reads two environment variables: `EDGELET_VERSION` and `EDGELET_GITHUB_REPO`.

### Start and provision

`install.sh` doesn't provision the node. On Linux it installs and starts the `edgelet` service. On macOS and Windows it starts `edgelet daemon` in the background with `nohup`, logging to `edgelet.0.log` in the platform's log directory.

To connect the node to a Controller:

```bash
edgelet --version
edgelet system status
edgelet config --a <controller-api-endpoint>
edgelet provision <provisioning-key>
```

Orchestrators such as `potctl` and `iofogctl` must not pass a provisioning key to `install.sh`. See [Deploy Edgelet in production](deployment.md#orchestrator-contract).

## How install.sh works

The script contains the files in `scripts/lib/`. It runs a fresh install, an upgrade (`--upgrade`) or a rollback (`--rollback`).

```mermaid
flowchart TD
  A[Parse arguments] --> B[detect_os / arch / init]
  B --> C{ACTION}
  C -->|install| F[Resolve version]
  C -->|upgrade| U[Read install-receipt]
  C -->|rollback| R[Read previous-release]
  F --> D[download_or_stage_binary]
  D --> VF[verify checksum]
  VF --> IB[install_binary_file]
  U --> U1[Backup config + cache old binary]
  U1 --> UD[download_or_stage_binary]
  UD --> V[verify checksum]
  V --> RB{Fat or thin OTA?}
  R --> R1[Resolve binary: cache / --bin-path / URL]
  R1 --> RB
  RB -->|fat| Q[drain + verify]
  Q -->|pass| SDP[stop data plane]
  SDP --> IB
  Q -->|fail| ABORT[exit; old binary stays]
  RB -->|thin, or docker/podman| SC[stop control only]
  SC --> IB
  IB --> ID[install_dirs + config]
  ID --> BS[copy_bundled_scripts]
  BS --> IU{linux?}
  IU -->|yes| INIT[install_init_unit → start services]
  IU -->|no| DONE[Done]
  INIT --> REC[write receipt on success]
  REC --> DONE
```

A fresh install writes the install receipt before the first start. An upgrade or rollback writes it after the services start. When the data plane had to restart, it also waits until the drain has verified.

### Paths the script uses

| Path | Role |
| --- | --- |
| `/var/backups/edgelet/` | Backup directory (`BACKUP_DIR`) |
| `/var/backups/edgelet/cache/` | Cached earlier binaries |
| `/var/backups/edgelet/install-receipt` | What is installed now |
| `/var/backups/edgelet/previous-release` | What to roll back to |
| `/usr/share/edgelet/` (Linux) | Bundled `install.sh`, `uninstall.sh`, configuration and CA samples |
| `/usr/local/share/edgelet/` (macOS) | Bundled `install.sh`, `uninstall.sh`, configuration and CA samples |
| `%ProgramData%\Edgelet\scripts\` (Windows) | Bundled `install.sh`, `uninstall.sh`, configuration and CA samples |

### Fresh install

1. `download_or_stage_binary` fetches the release binary and checks it against the `SHA256SUMS` of the release, or takes the one from `--bin-path`.
2. `install_dirs` creates the configuration, log, data, backup and share directories.
3. `install_binary_file` installs the binary to `/usr/local/bin/edgelet` or the platform's path.
4. `install_config_samples` adds samples and keeps an existing configuration, unless you pass `--force-config`.
5. `apply_container_engine_to_config` sets `containerEngine` and `containerEngineUrl`. It changes nothing when the active profile already has the engine, so a custom URL stays.
6. `write_install_receipt` records `install_method=install` or `install-airgap`.
7. `copy_bundled_scripts` copies `install.sh` and `uninstall.sh` to the platform's scripts directory.
8. `install_init_unit` installs the systemd, OpenRC or other unit and starts the daemon.

### Upgrade

An upgrade needs an installed binary and an `install-receipt`. Edgelet keeps running until the new binary passes its checksum.

1. Read the receipt: `installed_version`, `os`, `arch`, `source_url`, `binary_sha256`. The engine comes from `--container-engine`, else from the active profile in `config.yaml`, else from `container_engine` in the receipt.
2. Resolve the target version from `--version=`, or from GitHub's latest release.
3. Copy `/etc/edgelet/config.yaml` to `/var/backups/edgelet/config.yaml.<timestamp>`.
4. `cache_binary` copies the current thin binary to `cache/edgelet-<version>-<os>-<arch>`.
5. Download or stage the new binary and check its checksum.
6. Stop Edgelet and replace the binary. Microservices keep running, or are drained first; see [Upgrades and running microservices](#upgrades-and-running-microservices).
7. `save_service_files` keeps the current service files in `/usr/share/edgelet/previous-service/`, and `write_previous_release` records what to roll back to, including `config_backup_path`.
8. Refresh directories, configuration and bundled scripts.
9. `install_init_unit` installs and starts the `edgelet` service. It removes `edgelet-containerd` if the node still has it.
10. After that succeeds, write the install receipt with `install_method=upgrade` or `upgrade-airgap`.

```bash
sudo sh /usr/share/edgelet/install.sh --upgrade --version=v{{EDGELET_VERSION}}
sudo sh /usr/share/edgelet/install.sh --upgrade   # target: latest GitHub release
```

### Rollback

A rollback needs the `previous-release` file from the last successful upgrade.

1. Read `previous_version`, `previous_os`, `previous_arch`, `previous_download_url` and `config_backup_path`.
2. Use the cached binary `cache/edgelet-<previous_version>-<os>-<arch>` if it exists.
3. Otherwise use `--bin-path` (with `--airgap` if needed), or download from `previous_download_url`.
4. Stop Edgelet and replace the binary, as an upgrade does. With `docker` or `podman`, an install, upgrade or rollback also removes the `data/current` link if it belongs to another version. v1.1.5 and earlier would otherwise start that runtime instead of their own.
5. Restore the configuration from `config_backup_path`, unless you pass `--force-config`.
6. Put back the service files of the previous version and start them. With the embedded engine, an earlier version such as v1.1.5 has two services: `edgelet` and `edgelet-containerd`. If the saved files belong to another version or engine, the script installs the current service files.
7. After that succeeds, write the install receipt with `install_method=rollback`.

```bash
sudo sh /usr/share/edgelet/install.sh --rollback
```

## Upgrade state on disk

### install-receipt

The script writes `install-receipt` after every successful install, upgrade or rollback, with mode `600`. If an upgrade or rollback stops with an error, the receipt stays unchanged.

```text
installed_version=v1.2.3
os=linux
arch=arm64
container_engine=edgelet
source_url=https://github.com/eclipse-iofog/edgelet/releases/download/v1.2.3/edgelet-linux-arm64
installed_at=2026-06-06T12:00:00Z
install_method=upgrade
binary_sha256=<sha256>
```

`ReleaseManager.GetInstalledVersion()` reads `installed_version` from this file. If the file is missing, it uses the version of the running build, as `edgelet --version` prints it.

### previous-release

An upgrade writes `previous-release` after it replaces the thin binary. A failed drain never gets this far.

```text
previous_version=v1.2.2
previous_os=linux
previous_arch=arm64
previous_container_engine=edgelet
previous_download_url=https://github.com/.../edgelet-linux-arm64
previous_binary_sha256=<sha256>
config_backup_path=/var/backups/edgelet/config.yaml.20260606115900
```

### Binary cache

```text
/var/backups/edgelet/cache/edgelet-<version>-<os>-<arch>
```

A rollback uses the cache first. The version handler reports `readyToRollback` when there is a cached binary or `previous_download_url` answers (HTTP HEAD or `file://`).

## Fat runtime extraction

After an upgrade, the next start of the daemon:

1. Extracts the bundle to `/var/lib/edgelet/data/<new-hash>/`.
2. Points `data/current` at the new tree and `data/previous` at the old one.
3. Removes the other `data/<hash>/` trees and leftover `<hash>-tmp` directories. `current` and `previous` stay, so a rollback can reuse the earlier tree.

Operator commands (`edgelet ms`, `edgelet deploy` and the others) run in the thin process and never extract the bundle.

### Upgrades and running microservices

A version can hand microservices over when `edgelet version --verbose` prints `workload handover: yes`. With the embedded engine, `install.sh` checks the installed and the new version:

| Case | What `install.sh` does |
| --- | --- |
| Both versions can hand over | Stops Edgelet, replaces the binary, starts Edgelet. Microservices keep running. |
| One of the two cannot, for example v1.1.5 | Drains the microservices first. Each starts once afterwards. |
| `--drain`, or `--container-engine` names another engine | Drains the microservices first. |

With `docker` or `podman`, the script restarts Edgelet only, and the containers keep running. WebAssembly microservices whose shim cannot be taken over restart once. A rollback follows the same rules.

If the installed version cannot hand over, the drain runs while containerd is still up:

1. If the node has the `edgelet-containerd` service, as with v1.1.5, stop the `edgelet` service first. Otherwise it could start a microservice again during the drain.
2. Stop the microservices (SIGTERM, then SIGKILL for leftovers and processes that hold volumes). Verify that no process still holds `volumes/data/` or `volumes/shared/`. SIGKILL also ends a backup or another host process with an open volume file, so stop it before the upgrade.
3. If some are still running, try once more. If that fails too, `install.sh` starts the `edgelet` service again if it stopped it, and exits with `Microservices did not stop; nothing was changed`.
4. Stop Edgelet if it still runs, and the `edgelet-containerd` service if the node has it. Then replace the binary.

If microservices still run after the stop, the script starts the installed version again and exits with `Microservices are still running after the stop; the binary was not replaced`.

When the new binary's embed hash differs from the ready `data/current`, that drain unpacks only the fat runtime to `{diskDirectory}/data/.runtime-drain/edgelet` (by default `/var/lib/edgelet/data/.runtime-drain/edgelet`) and runs it from there. It doesn't extract the rest of the bundle or change `data/current`. The directory is created with mode `0750`, so `/run` can stay mounted `noexec`. The drain writes its verify marker to `/run/edgelet/drain-verified`.

A Controller-driven upgrade starts `/usr/share/edgelet/install.sh` as a detached process. At each start, Edgelet replaces `install.sh` and `uninstall.sh` in that directory with those of its own version and keeps the `GITHUB_REPO` line. If `install.sh` has no such line, Edgelet takes the address from `EDGELET_GITHUB_REPO` in `/usr/share/edgelet/flavor.env`. Other local changes to these files are lost. Set `EDGELET_GITHUB_REPO` for another download address. Its output goes to `/var/log/edgelet/ota-install.log`, which is emptied at the start of each attempt. A non-zero exit is recorded in the Edgelet log.

To see which bundle is installed and which one a binary carries:

```bash
# The installed embed hash is the directory name behind a ready current symlink.
readlink /var/lib/edgelet/data/current
/usr/local/bin/edgelet version --verbose
```

What happens to running workloads is covered in [Edgelet workload continuity](workload-continuity.md). The journal and `install.sh` messages for a failed drain are in [Troubleshoot Edgelet](troubleshooting.md#leftover-process-holding-a-volume).

For a coordinated rollback, the Controller or an operator runs `install.sh --rollback`. If the earlier tree is still in `data/previous`, Edgelet reuses it.

## Upgrade readiness

Edgelet never upgrades itself. It reports two flags, `readyToUpgrade` and `readyToRollback`, to tell the Controller that it can accept a version command. The Controller client sends them in the status heartbeat.

### Scan loop

When the daemon starts, the Controller client runs `upgradeScanWorker` (`internal/fieldagent/workers.go`). It runs the `version.Handler` readiness checks at boot and then on a timer:

- The interval is `upgradeScanFrequency`, in hours. Default: `24`. CLI alias: `uf`.
- The worker updates `FieldAgentStatus.ReadyToUpgrade` and `ReadyToRollback`.
- The status sent to the Controller uses the keys `isReadyToUpgrade` and `isReadyToRollback`.

A change to the receipt shows up at the next scan, so readiness can lag by up to one interval.

### Ready to upgrade

Every condition must hold (`internal/version/handler.go`):

| Condition | Why it fails |
| --- | --- |
| No upgrade in progress | Within 60 seconds after `ChangeVersion` started `install.sh` |
| Not `EDGELET_DAEMON=container` | Container deployments compare image tags instead |
| Not Windows | Native upgrades aren't implemented on Windows |
| `/usr/share/edgelet/install.sh` exists | The bundled script is missing, so the install is incomplete |
| Daemon healthy | The supervisor status isn't `Running` |
| `installed_version` differs from the target | The node already runs the target version |

`ReleaseManager.GetCandidateVersion` resolves the target version:

1. From the Controller's action fields `version`, `targetVersion` or `target`.
2. If none is set, from GitHub: `GET /repos/{repo}/releases/latest`, field `tag_name`. The repository is `EDGELET_GITHUB_REPO` if it is set for the service, else the one in the `GITHUB_REPO` line of `/usr/share/edgelet/install.sh`.

For example, with `v1.2.2` installed and `v1.2.3` as GitHub's latest release, `readyToUpgrade` is `true`.

### Ready to roll back

| Condition | Why it fails |
| --- | --- |
| No upgrade in progress | The same 60-second window |
| Not container mode | Container deployments roll back by image |
| Not Windows | Native rollback isn't implemented on Windows |
| `previous-release` exists and is readable | No earlier upgrade is recorded |
| A cached binary exists, or `previous_download_url` answers | There is nothing to restore |

### Check readiness on the node

```bash
# Receipt and running version
grep installed_version /var/backups/edgelet/install-receipt
edgelet --version

# Bundled script, needed for Controller-driven upgrades
test -f /usr/share/edgelet/install.sh && echo ok

# Rollback state
cat /var/backups/edgelet/previous-release
ls /var/backups/edgelet/cache/
```

## Controller-driven upgrade

When the Controller sets `changes.version=true`, the Controller client fetches the version command. If the node is ready, it starts `install.sh` in the background.

```mermaid
sequenceDiagram
  participant Ctl as Controller
  participant FA as Field Agent
  participant VH as Version Handler
  participant Disk as ota-reprovision-pending
  participant IS as install.sh

  FA->>Ctl: Status heartbeat (isReadyToUpgrade=true)
  Ctl->>FA: changes.version=true
  FA->>Ctl: GET version
  Note over Ctl,FA: versionCommand, semver, provisionKey, expirationTime (Unix ms)
  FA->>VH: ChangeVersion(normalized action)
  VH->>VH: isValidChangeVersionOperation()
  alt ready
    VH->>Disk: write pending (provisionKey, expiry) chmod 600
    VH->>IS: detached sh /usr/share/edgelet/install.sh --upgrade|--rollback
    IS->>IS: stop → replace binary → install_init_unit start
    FA->>Disk: read pending on Start()
    alt expiry valid
      FA->>Ctl: POST provision(provisionKey)
      Note over FA,Ctl: stable iofogUuid, new privateKey
      FA->>Disk: delete pending
    else expired
      FA->>Ctl: GET version (one refresh)
    end
  else not ready
    VH-->>FA: no-op (command ignored)
  end
```

### Version command

Edgelet fetches the command from the Controller's `version` endpoint when `changes["version"]` is true. The Controller sends a flat object. Controller v3.8 and later add `semver` when the command names a target version:

```json
{
  "versionCommand": "upgrade",
  "provisionKey": "<one-time-key>",
  "expirationTime": 1718380800000,
  "semver": "1.0.0-beta.3"
}
```

Edgelet also accepts the older nested form and converts it:

```json
{
  "versionCommand": {
    "command": "UPGRADE",
    "version": "v1.2.3",
    "provisionKey": "<one-time-key>",
    "expirationTime": 1718380800000
  }
}
```

| Field | Values |
| --- | --- |
| `versionCommand` | `upgrade` or `rollback` as a string, or a nested object with `command` |
| `semver` | Target version. Takes precedence over `version` and `target`. Left out when not set, never `null`. |
| `provisionKey` | One-time key to provision again, issued for both upgrade and rollback |
| `expirationTime` | Unix time in milliseconds, as a JSON number or a decimal string. Usually about 20 minutes ahead. |

### Provision again after an upgrade

A Controller-driven upgrade replaces the node's ed25519 key and keeps its `iofogUuid`:

1. Before it starts `install.sh`, the version handler writes `/var/backups/edgelet/ota-reprovision-pending`.
2. `install.sh` stops the daemon, replaces the binary and restarts it through the init system.
3. When the Controller client starts and the receipt's `install_method` is `upgrade`, `upgrade-airgap` or `rollback`, it reads the pending file. If `expirationTime` hasn't passed, it calls `POST provision` with the stored key.
4. On success, Edgelet deletes the pending file, rotates its JWT, clears the Edge Guard baseline and sends `postFogConfig`.
5. If the key expired during the upgrade, Edgelet fetches the version once more to get a new key. If that fails, it logs a warning, keeps its old credentials and tries again on the next upgrade scan.

A manual `install.sh` run doesn't write a pending file, so the node keeps its key.

Without a target version, the node is ready only when the latest release is newer than the installed version. A named target can also be an older version. `ChangeVersion` checks readiness again before it starts the script. A command that arrives while the node isn't ready is ignored.

Edgelet starts the script in a new session (`Setsid`), so the upgrade continues when the daemon stops:

```text
sh /usr/share/edgelet/install.sh --upgrade [--version=<target>]
sh /usr/share/edgelet/install.sh --rollback
```

## Upgrade and roll back by hand

Use the bundled script, so manual and Controller-driven upgrades run the same code:

```bash
# Upgrade to a given release
sudo sh /usr/share/edgelet/install.sh --upgrade --version=v{{EDGELET_VERSION}}

# Upgrade to the latest GitHub release
sudo sh /usr/share/edgelet/install.sh --upgrade

# Roll back to the release in previous-release
sudo sh /usr/share/edgelet/install.sh --rollback

# Upgrade offline
sudo sh /usr/share/edgelet/install.sh --upgrade --airgap \
  --bin-path=/tmp/edgelet-linux-arm64 \
  --expected-sha256=<hash> \
  --version=v{{EDGELET_VERSION}}
```

A manual run does the same steps as a Controller-driven one, including the service stop and start through `install_init_unit` on Linux.

## Edgelet in a container

When Edgelet runs from a release image with `EDGELET_DAEMON=container`, the image comes from one of these registries:

- `ghcr.io/eclipse-iofog/edgelet:<tag>`
- `ghcr.io/datasance/edgelet:<tag>` (same image, other publisher)

| Behaviour | Detail |
| --- | --- |
| `install.sh` upgrades | Not used. The version handler logs the command and returns. |
| Readiness | Compares the running image tag with the Controller's target. |
| Upgrade | The orchestrator changes the image tag and restarts the pod or service. |

See [Deploy Edgelet in production](deployment.md#container-image-linux).

## Uninstall

```bash
sudo sh uninstall.sh
sudo sh uninstall.sh --remove-data   # also deletes the configuration, data and backup directories
```

On Linux, `uninstall.sh` stops the microservices of the embedded engine and removes their network. If they run while the service is stopped, it starts Edgelet once more to stop them. In Docker and Podman, it stops and removes the containers that Edgelet created, and the network `edgelet` if no other container uses it. For this it needs the `docker` or `podman` command, and it looks only at `/var/run/docker.sock` and at Podman of the root user. If the engine doesn't answer, the script says so and continues. Remove the containers yourself then, and also when `containerEngineUrl` names another socket. With `--remove-data`, it deletes no data and ends with an error when Edgelet or a microservice cannot be stopped, or something below the data directories stays mounted. A disk mounted at `/var/lib/edgelet` or `/var/lib/edgelet-containerd` is emptied and stays mounted.

Each platform keeps a copy of the script:

| Platform | Command |
| --- | --- |
| Linux | `sudo sh /usr/share/edgelet/uninstall.sh` |
| macOS | `sudo sh /usr/local/share/edgelet/uninstall.sh` |
| Windows | `sh %ProgramData%\Edgelet\scripts\uninstall.sh` |

On OpenRC, the script waits until the microservices have stopped, for up to 120 seconds, before it removes files. Set `EDGELET_CONTAINERD_STOP_SEC` to change the limit. If the limit is reached, the script prints a warning and continues.

## Integration tests

```bash
sudo ./test/install/install-linux.sh           # Linux host; installs Edgelet there
./test/embedded/run-all.sh --ci --arch=arm64   # Lima VM on macOS
```

## Troubleshooting

| Symptom | What to check |
| --- | --- |
| `readyToUpgrade` is never true | The receipt version and the target, the daemon's health, and whether `/usr/share/edgelet/install.sh` exists |
| A Controller upgrade does nothing | Readiness was false when the command arrived. Look for the version handler in the daemon logs. |
| Rollback fails | `previous-release` is missing, the cache was deleted, or the URL doesn't answer |
| Microservices stop during an upgrade | One of the two versions can't hand microservices over, for example v1.1.5. See [Upgrades and running microservices](#upgrades-and-running-microservices). |
| The upgrade exits with `drain did not verify` | The old binary is still installed. Check the journal for `module=RUNTIME_BOOTSTRAP`, and see [Troubleshoot Edgelet](troubleshooting.md#leftover-process-holding-a-volume). |
| `volume in use by a leftover process` | A host process still holds the volume. Don't run `edgelet volume rm`. See [Troubleshoot Edgelet](troubleshooting.md#leftover-process-holding-a-volume). |

For other daemon and service problems, see [Troubleshoot Edgelet](troubleshooting.md).

## Related pages

- [Deploy Edgelet in production](deployment.md): layout, engines, provisioning and the `potctl` contract
- [Edgelet architecture](architecture.md): thin and fat binaries, upgrade diagram
- [Edgelet init systems](init-systems.md): init templates per system
- [Edgelet workload continuity](workload-continuity.md): what happens to microservices across restarts
- [Edgelet persistence](persistence.md): SQLite across upgrades
- [Packaging layout](../../packaging/PACKAGING-STRUCTURE.md)
