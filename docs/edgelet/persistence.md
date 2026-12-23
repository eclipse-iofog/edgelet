---
title: Edgelet persistence
description: Back up and restore Edgelet's SQLite database, upgrade its schema in place, and see how Edgelet stores secrets and state on disk.
audience: operator
---

# Edgelet persistence

Edgelet keeps its state on the node in one SQLite database. This page covers backup and restore, schema upgrades, which upgrades need a wipe, how secrets are stored at rest, and the known limits of the schema. It is for operators who maintain nodes.

There is no backup command in the CLI or the EdgeletAPI. You stop the services and copy the files.

## Database location

| Item | Value |
|------|--------|
| Config key | `diskDirectory` (alias `dl`) in `/etc/edgelet/config.yaml` |
| Default directory | `/var/lib/edgelet/` |
| Database file | `{diskDirectory}/edgelet.db` |
| WAL sidecars | `{diskDirectory}/edgelet.db-wal`, `{diskDirectory}/edgelet.db-shm` (when WAL journal is active) |

Resolve the path on a running node:

```bash
grep diskDirectory /etc/edgelet/config.yaml
edgelet system info -o json | jq -r '.diskDirectory'
```

On open, Edgelet creates `diskDirectory` with mode 0700 if missing. SQLite runs with WAL journal mode (`_journal_mode=WAL`) and `_synchronous=FULL`, so every commit is on disk before Edgelet continues. A node that loses power right after `edgelet provision` stays provisioned.

The schema version in this release is 6. A fresh install applies the embedded migrations `001_edgelet_schema_v1.sql` to `006_edgelet_schema_v6.sql` in order and records version 6 in `schema_versions`. A node on schema v1 to v5 upgrades in place the first time a schema-v6 binary starts; no wipe is needed. Back up `edgelet.db` (with its WAL files), `volumes/data/`, `volumes/shared/`, `models/` and `knowledge/` before that first start. See [Back up a node](#back-up-a-node) and [Schema v6](#schema-v6-in-place-from-v5). A database from before schema v1 can't be upgraded in place; see [Wipe-only upgrade](#wipe-only-upgrade).

## What the database holds

Tables are grouped by source prefix (schema v4 extends v3, which extends v2, which extends v1):

| Prefix | Examples | Contents |
|--------|----------|----------|
| `controller_*` | `controller_microservices`, `controller_registries`, `controller_volume_mounts`, `controller_models`, `controller_knowledge`, `controller_runtime_classes` | Controller snapshot (MS list, registries, volume mounts, fleet models, fleet Knowledge, fleet RuntimeClass) |
| `agent_*` | `agent_credentials`, `agent_edgeguard_signature` | Agent identity and EdgeGuard material |
| `local_*` | `local_workloads`, `local_registries`, `local_models`, `local_knowledge`, `local_runtime_classes`, `local_service_account_tokens`, … | EdgeletAPI deploy, local registries, local models, local Knowledge, applied RuntimeClass, RBAC tokens |
| `system_*` | `system_control_plane` | Singleton ControlPlane deployment row |
| `runtime_*` | `runtime_container_refs` | CRI/Docker workload and sandbox IDs (`scope` = `controller` \| `local`) |
| (unprefixed) | `model_refs`, `knowledge_refs`, `persistent_volumes` | Explicit keep-alive refs for model and Knowledge prune; persistent `VOLUME` ownership ledger (schema v3) |

Registry tables (`local_registries`, `controller_registries`) include `type` (`oci` \| `hf`), `ca_b64`, and `insecure`.

Image layers and containerd state live outside `diskDirectory` (for example `/var/lib/edgelet-containerd/` on the embedded engine). Model artifacts live under `{diskDirectory}/models/`. Knowledge artifacts live under `{diskDirectory}/knowledge/`. Backing up `edgelet.db` does not back up pulled images, running container filesystems, model files, or Knowledge files.

Stateful `VOLUME` mappings persist files under `{diskDirectory}/volumes/data/` (private, per microservice UUID) and `{diskDirectory}/volumes/shared/` (shared, node-global name) outside SQLite. Include both trees in backups for stateful workloads. See [Edgelet volumes](volumes.md). Include `{diskDirectory}/models/` when you need to restore pulled models without re-downloading: see [Edgelet model artifacts](models.md). Include `{diskDirectory}/knowledge/` when you need to restore pulled Knowledge without re-downloading: see [Edgelet Knowledge artifacts](knowledge.md).

## Back up a node

Back up when you need to preserve controller/local desired state across reinstall, disk migration, or disaster recovery on the same Edgelet schema family (v1 to v6). A v1 to v5 database is upgraded in place to v6 the next time a schema-v6 binary opens it.

### Prerequisites

- Root or sudo on the edge node
- Enough disk space for a copy of `edgelet.db`, WAL sidecars, and `{diskDirectory}/volumes/data/` plus `{diskDirectory}/volumes/shared/` when backing up stateful workloads
- Maintenance window: workloads stop while services are down

### 1. Stop services

Stop Edgelet first so the daemon can checkpoint WAL and close SQLite cleanly.

```bash
sudo systemctl stop edgelet.service
```

If the node uses the embedded `edgelet` engine, also stop containerd:

```bash
sudo systemctl stop edgelet-containerd.service 2>/dev/null || true
```

For `containerEngine: docker` or `podman`, only `edgelet.service` is required.

Confirm nothing holds the DB open:

```bash
sudo lsof /var/lib/edgelet/edgelet.db 2>/dev/null || true
```

(Adjust the path if `diskDirectory` is non-default.)

### 2. Copy database files

Set `DISK` to your `diskDirectory`, then copy the database and any WAL sidecars:

```bash
DISK=/var/lib/edgelet
BACKUP_DIR=/root/edgelet-db-backup-$(date +%Y%m%d-%H%M%S)
sudo mkdir -p "$BACKUP_DIR"
sudo cp -a "$DISK/edgelet.db" "$BACKUP_DIR/"
[ -f "$DISK/edgelet.db-wal" ] && sudo cp -a "$DISK/edgelet.db-wal" "$BACKUP_DIR/"
[ -f "$DISK/edgelet.db-shm" ] && sudo cp -a "$DISK/edgelet.db-shm" "$BACKUP_DIR/"
sudo chmod 700 "$BACKUP_DIR"
ls -la "$BACKUP_DIR"
```

Copy persistent volume trees (stateful workloads):

```bash
if [ -d "$DISK/volumes/data" ]; then
  sudo mkdir -p "$BACKUP_DIR/volumes"
  sudo cp -a "$DISK/volumes/data" "$BACKUP_DIR/volumes/"
fi
if [ -d "$DISK/volumes/shared" ]; then
  sudo mkdir -p "$BACKUP_DIR/volumes"
  sudo cp -a "$DISK/volumes/shared" "$BACKUP_DIR/volumes/"
fi
```

Optional: copy pulled model and Knowledge artifacts (can be large):

```bash
if [ -d "$DISK/models" ]; then
  sudo cp -a "$DISK/models" "$BACKUP_DIR/"
fi
if [ -d "$DISK/knowledge" ]; then
  sudo cp -a "$DISK/knowledge" "$BACKUP_DIR/"
fi
```

After a graceful `systemctl stop edgelet`, Edgelet runs `PRAGMA wal_checkpoint(TRUNCATE)` on close; often only `edgelet.db` is needed. If you copy while the daemon was not stopped cleanly, include `-wal` and `-shm` or the backup may be inconsistent.

### 3. Archive (optional)

```bash
sudo tar -czf "$BACKUP_DIR.tar.gz" -C "$(dirname "$BACKUP_DIR")" "$(basename "$BACKUP_DIR")"
```

Store the archive off-node. Treat it as sensitive (see [Secrets at rest](#secrets-at-rest)).

### 4. Start services

```bash
sudo systemctl start edgelet-containerd.service 2>/dev/null || true
sudo systemctl start edgelet.service
```

Verify:

```bash
edgelet system status -o json | jq '{state, containerEngine}'
sudo journalctl -u edgelet -n 30 --no-pager
```

## Restore a node

Restore onto a node that runs a schema-v6 binary. An older v1 to v5 database migrates to v6 when the daemon starts. Restoring a pre–v1 backup onto a current binary is unsupported: use [wipe-only upgrade](#wipe-only-upgrade) and let the controller/EdgeletAPI repopulate state instead.

### Steps

1. Stop `edgelet.service` and `edgelet-containerd.service` (if present), same as backup.
2. Replace files under `diskDirectory`:
   - Remove current DB files: `edgelet.db`, `edgelet.db-wal`, `edgelet.db-shm`
   - Copy backup files into place with ownership/mode consistent with the edgelet user (typically root on bare metal).
3. Start `edgelet-containerd.service` (if used), then `edgelet.service`.
4. On start, Edgelet runs `PRAGMA integrity_check`: if the file is corrupt, the supervisor does not start and logs an integrity error.

```bash
DISK=/var/lib/edgelet
sudo systemctl stop edgelet.service edgelet-containerd.service 2>/dev/null || true
sudo rm -f "$DISK/edgelet.db" "$DISK/edgelet.db-wal" "$DISK/edgelet.db-shm"
sudo cp -a /path/to/backup/edgelet.db "$DISK/"
[ -f /path/to/backup/edgelet.db-wal ] && sudo cp -a /path/to/backup/edgelet.db-wal "$DISK/"
[ -f /path/to/backup/edgelet.db-shm ] && sudo cp -a /path/to/backup/edgelet.db-shm "$DISK/"
sudo chmod 700 "$DISK"
# Restore persistent VOLUME trees
# sudo rm -rf "$DISK/volumes/data" "$DISK/volumes/shared"
# sudo mkdir -p "$DISK/volumes"
# sudo cp -a /path/to/backup/volumes/data "$DISK/volumes/"
# sudo cp -a /path/to/backup/volumes/shared "$DISK/volumes/"
# Optional: restore model artifacts
# sudo rm -rf "$DISK/models"
# sudo cp -a /path/to/backup/models "$DISK/"
# Optional: restore Knowledge artifacts
# sudo rm -rf "$DISK/knowledge"
# sudo cp -a /path/to/backup/knowledge "$DISK/"
sudo systemctl start edgelet-containerd.service 2>/dev/null || true
sudo systemctl start edgelet.service
```

Not covered: HA, replication, or online hot backup. Edgelet does not ship Litestream or a second SQL tier.

## Schema v2 (in-place from v1)

Schema v2 adds registry `type` / TLS columns, model tables, catalog bind columns, expanded microservice container fields, fleet RuntimeClass snapshot, and RuntimeClass `source`. A schema-v2 binary applies migration `002_edgelet_schema_v2.sql` automatically. No wipe is required for v1 → v2. A later schema-v3 binary then applies `003` (see [Schema v3](#schema-v3-in-place-from-v2)).

Before the first schema-v2 binary opens a v1 database: stop `edgelet.service` (and `edgelet-containerd.service` when used) and copy `edgelet.db` plus any `-wal` / `-shm` sidecars off-node. The upgrade is in-place and does not delete rows, but a backup is the only rollback if the host fails mid-migration.

| Change | Detail |
|--------|--------|
| `local_registries` / `controller_registries` | Columns `type` (`oci` \| `hf`, default `oci`), `ca_b64`, `insecure`. Local built-ins: id 1 `docker.io`, id 2 `from_cache`, id 3 `https://huggingface.co` (`hf`). Hugging Face Hub is not seeded on the controller table. |
| `local_models` | Local `kind: Model` rows and pull state, plus `source` (`local` \| `managed`, default `local`) |
| `controller_models` | Fleet snapshot. Primary key is `uuid`; `name` is unique. `getChanges` `models` replace-all + pull |
| `controller_runtime_classes` | Fleet RuntimeClass snapshot (`name` PK + `handler`). Replace-all like other controller tables |
| `local_runtime_classes.source` | Applied class provenance: `local` \| `managed` (default `local`). Managed wins `name` while provisioned |
| `controller_microservices` | Catalog JSON (`models`) and typed container columns (`run_as_group`, `cpus`, `memory_reservation`, `memory_swap`, `shm_size`, `working_dir`, `read_only_root_filesystem`, plus JSON text for `sysctls`, `ulimits`, `devices`, `tmpfs`, `entrypoint`, `commands`) |
| `model_refs` | Catalog bind refs so prune and `model rm` do not delete in-use artifacts |

Backup `{diskDirectory}/models/` in addition to `edgelet.db` if you need pulled weights without a re-download. See [Edgelet model artifacts](models.md).

Confirm schema version after start (optional, on node with `sqlite3`):

```bash
sqlite3 /var/lib/edgelet/edgelet.db 'SELECT MAX(version) FROM schema_versions;'
# expect: 2
```

## Schema v3 (in-place from v2)

Schema v3 adds the persistent-volume ownership ledger (`persistent_volumes`). A schema-v3 binary applies migration `003_edgelet_schema_v3.sql` automatically. No wipe is required for v2 → v3 (or v1 → v3).

Before the first schema-v3 binary opens a v1 or v2 database: stop `edgelet.service` (and `edgelet-containerd.service` when used) and copy `edgelet.db` plus any `-wal` / `-shm` sidecars and `{diskDirectory}/volumes/data/` plus `{diskDirectory}/volumes/shared/` off-node. The upgrade is in-place and does not delete volume files, but a backup is the only rollback if the host fails mid-migration.

| Change | Detail |
|--------|--------|
| `persistent_volumes` | One row per consumer of a persistent `VOLUME` claim: `(ms_uuid, volume_name)` with `scope` (`private` \| `shared`, default `private`), `kind` (`workload` \| `controlplane`), `host_path`, and timestamps. Local and controller microservices share this table. |

Existing on-disk `volumes/data/{uuid}/*` directories are recorded as private on first open. Shared claims appear only after a microservice is applied with `scope: shared`. See [Edgelet volumes](volumes.md).

Confirm schema version after start (optional, on node with `sqlite3`):

```bash
sqlite3 /var/lib/edgelet/edgelet.db 'SELECT MAX(version) FROM schema_versions;'
# expect: 3
```

## Schema v4 (in-place from v3)

Schema v4 adds Knowledge artifact tables and the microservice Knowledge catalog column. A schema-v4 binary applies migration `004_edgelet_schema_v4.sql` automatically. No wipe is required for v3 → v4 (or v1/v2 → v4).

Before the first schema-v4 binary opens a v1–v3 database: stop `edgelet.service` (and `edgelet-containerd.service` when used) and copy `edgelet.db` plus any `-wal` / `-shm` sidecars and `{diskDirectory}/knowledge/` off-node (plus `models/` and volume trees if you already back those up). The upgrade is in-place and does not delete rows or on-disk Knowledge trees, but a backup is the only rollback if the host fails mid-migration.

| Change | Detail |
|--------|--------|
| `local_knowledge` | Local `kind: Knowledge` rows and pull state, plus `source` (`local` \| `managed`, default `local`) and optional `format` hint |
| `controller_knowledge` | Fleet snapshot. Primary key is `uuid`; `name` is unique. `getChanges` `knowledge` replace-all + pull |
| `knowledge_refs` | Catalog bind refs so prune and `knowledge rm` do not delete in-use artifacts |
| `controller_microservices.knowledge` | Catalog JSON (same shape as the `models` column: `bindPath`, `permissions`, `items[].name`) |

Backup `{diskDirectory}/knowledge/` in addition to `edgelet.db` if you need pulled retrieval artifacts without a re-download. See [Edgelet Knowledge artifacts](knowledge.md).

Confirm schema version after start (optional, on node with `sqlite3`):

```bash
sqlite3 /var/lib/edgelet/edgelet.db 'SELECT MAX(version) FROM schema_versions;'
# expect: 4 on a schema-v4 binary, 5 on a schema-v5 binary
```

## Schema v5 (in-place from v4)

Schema v5 adds one column, `controller_microservices.supplemental_groups`: the list of numeric host group IDs for a Controller-managed microservice, stored as JSON with the default `'[]'`. It was added in Edgelet 1.1.3. A schema-v5 binary applies `005_edgelet_schema_v5.sql` automatically. No wipe is needed for v4 to v5, or from any earlier version from v1.

Back up as for earlier schema upgrades before the first start of a schema-v5 binary. The migration only adds a column with a default, so existing rows keep their behaviour.

Confirm the schema version after start (optional, on a node with `sqlite3`):

```bash
sqlite3 /var/lib/edgelet/edgelet.db 'SELECT MAX(version) FROM schema_versions;'
# expect: 5 on a schema-v5 binary, 6 on a schema-v6 binary
```

## Schema v6 (in-place from v5)

Schema v6 adds one column, `controller_microservices.service_account`: the service account of a Controller-managed microservice as the Controller last sent it, stored as JSON, or `NULL` when it has none. Edgelet uses it when it starts while the Controller is unreachable. A schema-v6 binary applies `006_edgelet_schema_v6.sql` automatically. No wipe is needed for v5 to v6, or from any earlier version from v1.

Back up as for earlier schema upgrades before the first start of a schema-v6 binary. After the upgrade the column is `NULL` until the next sync with the Controller fills it.

Confirm the schema version after start (optional, on a node with `sqlite3`):

```bash
sqlite3 /var/lib/edgelet/edgelet.db 'SELECT MAX(version) FROM schema_versions;'
# expect: 6
```

## Wipe-only upgrade

Pre–schema-v1 databases only: Edgelet does not migrate in-place from the old incremental schema (migrations 001–011 era) to v1. Operators on dev or lab nodes that already had an `edgelet.db` from pre–v1 builds must delete the database before the first schema-v1 (or later) binary run.

Every upgrade from v1 to v6 is in place; see [Schema v2](#schema-v2-in-place-from-v1), [Schema v3](#schema-v3-in-place-from-v2), [Schema v4](#schema-v4-in-place-from-v3), [Schema v5](#schema-v5-in-place-from-v4) and [Schema v6](#schema-v6-in-place-from-v5). Don't wipe a database just to pick up new columns or tables.

### Procedure

```bash
sudo systemctl stop edgelet.service edgelet-containerd.service 2>/dev/null || true

DISK=/var/lib/edgelet   # or your diskDirectory
sudo rm -f "$DISK/edgelet.db" "$DISK/edgelet.db-wal" "$DISK/edgelet.db-shm"

sudo systemctl start edgelet-containerd.service 2>/dev/null || true
sudo systemctl start edgelet.service
```

After wipe:

- The Controller sends its microservices and registries again at the next sync.
- Local workloads and ControlPlane require re-deploy via EdgeletAPI/CLI if you relied on local state.
- Legacy JSON file → SQLite import (`MigrateJSONToSQLite`) is removed: do not expect old JSON caches to repopulate the DB.

Confirm schema version after start (optional, on node with `sqlite3`):

```bash
sqlite3 /var/lib/edgelet/edgelet.db 'SELECT MAX(version) FROM schema_versions;'
# expect: 6  (after a wipe, a schema-v6 binary applies 001 to 006)
```

## Runtime checks

| Event | Behavior |
|-------|----------|
| Open | `PRAGMA integrity_check` must return `ok`; otherwise startup fails hard |
| Graceful stop | `PRAGMA wal_checkpoint(TRUNCATE)` before closing the connection (`systemctl stop edgelet`) |

If integrity fails after restore or disk errors, treat the DB as damaged: restore from a known-good backup or wipe and reconcile from controller/local deploys.

## Secrets at rest

### Sensitive data in SQLite

| Data | Tables / columns (examples) |
|------|-----------------------------|
| Registry credentials | `controller_registries.password`, `local_registries.password` |
| Agent private key | `agent_credentials.private_key_b64` |
| EdgeGuard JWT | `agent_edgeguard_signature.signature_jwt` |
| Service account material | `local_service_account_tokens` (`token_sha256`, `claims_json`, `rules_by_group_json`, …) |
| Volume / MS config blobs | JSON/text columns on controller and local tables |

Edgelet doesn't encrypt these fields itself.

### Trust boundary

Protection relies on edge node tenancy and host filesystem controls:

- `diskDirectory` is created with mode 0700.
- The SQLite file must not be world-readable; limit backup archives to admin access.
- A single `edgelet` process holds one DB (`store.GetInstance()` singleton).
- Physical or root access to the node implies read access to the DB and backups.

### Not covered by Edgelet

- SQLCipher or field-level encryption
- TPM-sealed keys or OS full-disk encryption policy (operator choice outside Edgelet)
- Centralized secrets vault sync into SQLite

## JSON columns

Several tables store structured data as JSON text columns instead of child tables. For example:

| Table | JSON / blob columns |
|-------|------------------------|
| `controller_microservices` | `port_mappings`, `volume_mappings`, `env_vars`, `args`, `annotations`, … |
| `controller_volume_mounts` | `microservices`, `data` |
| `local_service_account_tokens` | `rules_by_group_json`, `claims_json` |
| `local_workloads` | `manifest_yaml` (YAML blob) |

This keeps queries and migrations simple. To query one of these fields, read the JSON in the column.

## Regression tests on Lima

Integration tests assume a fresh database. Wipe the VM disk or delete `edgelet.db` (+ WAL/SHM) on the Lima guest before running the gates below. A current binary applies the migrations up to schema v6.

### Prerequisites

- `limactl` and Lima VMs (see each suite’s `run-all.sh` header; typical names: `iofog-test`, `edgelet-engine-lifecycle`).
- Repo root as working directory.

### Wipe DB inside a Lima VM (before IT)

```bash
# Replace INSTANCE with your VM name (e.g. iofog-test)
limactl shell INSTANCE -- sudo systemctl stop edgelet.service edgelet-containerd.service 2>/dev/null || true
limactl shell INSTANCE -- sudo rm -f /var/lib/edgelet/edgelet.db /var/lib/edgelet/edgelet.db-wal /var/lib/edgelet/edgelet.db-shm
```

For a completely clean slate, recreate or reset the Lima instance per [Deploy Edgelet in production](deployment.md) embedded-engine section, then run setup scripts once.

### Run gates (from repo root)

```bash
./test/control-plane/run-all.sh
./test/workload-continuity/run-all.sh
./test/embedded/run-all.sh
```

### Unit gate (no Lima)

```bash
go test ./internal/store/... ./internal/fieldagent/... ./internal/processmanager/... \
  ./internal/runtimeapi/... ./internal/edgeletapi/... ./internal/auth/... -short -count=1
```

## Related documentation

| Document | Topic |
|----------|--------|
| [Install Edgelet](installation.md) | Install, OTA, upgrade/rollback |
| [Deploy Edgelet in production](deployment.md) | systemd units, `diskDirectory` layout |
| [Troubleshoot Edgelet](troubleshooting.md) | Daemon won't start (includes disk space under `/var/lib/edgelet`) |
| [Run a Controller on an Edgelet node](control-plane.md) | ControlPlane redeploy after DB wipe |
| [Edgelet container engines](container-engine.md) | `/var/lib/edgelet` vs `edgelet-containerd` data paths |
| [Edgelet volumes](volumes.md) | `volumes/data/` and `volumes/shared/` lifecycle and backup scope |
| [Edgelet model artifacts](models.md) | `{diskDirectory}/models/` layout, pull, prune |
| [Edgelet Knowledge artifacts](knowledge.md) | `{diskDirectory}/knowledge/` layout, pull, prune |
