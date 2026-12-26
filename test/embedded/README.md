# Embedded Containerd Integration Tests

End-to-end integration tests for **edgelet** with the embedded containerd engine
(`containerEngine: edgelet`). All tests run inside a Lima Linux VM on macOS.

## Directory Structure

```
test/embedded/
├── run-all.sh              # Master runner — setup → build → VM → install → test (cgroups v2)
├── run-all-cgroup-v1.sh    # Hybrid cgroup v1 suite — iofog-test-v1 + lima-ubuntu-v1.yaml
├── setup.sh                # Install macOS prerequisites via Homebrew
├── build.sh                # Embed pipeline + cross-compile unified linux/arm64 (or amd64) binary
├── vm-start.sh             # Create / start the Lima Ubuntu VM
├── vm-install.sh           # install.sh with the embedded engine; skipped when the VM runs this build
├── vm-test.sh              # Run all test assertions inside VM
├── vm-test-cgroup-v1.sh    # Hybrid v1 gate: host probe, status, deploy smoke
├── volume-drain.sh         # Drain with a locked persistent volume; upgrade with --drain
├── vm-stop.sh              # Stop (and optionally delete) the VM
├── lima-ubuntu.yaml        # Lima VM definition (Ubuntu 24.04, cgroups v2, overlayfs)
├── lima-ubuntu-v1.yaml     # Lima VM definition (hybrid cgroup v1)
└── lib/
    ├── log.sh              # Shared colour logging + assert helpers
    └── cgroup-v1-host.sh   # cgroup_v1_hybrid_host_ready (shared with vm-test-cgroup-v1.sh)
```

## Quick Start

```bash
# From the repository root:

# Full pipeline (first run ~5-10 minutes including VM boot + image pull):
./test/embedded/run-all.sh

# On subsequent runs (VM already running, binaries already built):
./test/embedded/run-all.sh --skip-setup --skip-build --skip-start
# or just rerun the test script directly:
./test/embedded/vm-test.sh

# Hybrid cgroup v1 suite (separate VM):
./test/embedded/run-all-cgroup-v1.sh
```

## Prerequisites

Installed automatically by `setup.sh`:

| Tool | Purpose |
|---|---|
| [Lima](https://github.com/lima-vm/lima) 0.14+ | Linux VM manager for macOS (vzNAT requires 0.14+; macOS 13.0+ for VZ) |
| `jq` | Host-only: Lima `limactl list --json` parsing (guest tests use `grep` / `edgelet` CLI) |
| `aarch64-unknown-linux-gnu-gcc` | CGO cross-compiler (Apple Silicon) |
| `x86_64-unknown-linux-gnu-gcc` | CGO cross-compiler (Intel Mac) |

**Networking**: The Lima config uses `vzNAT` so the VM gets a host-reachable IP without socket_vmnet or sudoers. Requires Lima 0.14+ and macOS 13.0+ when using `vmType: vz`.

## Options

```
./test/embedded/run-all.sh [options]

  --skip-setup      Skip Homebrew prerequisite installation
  --skip-build      Skip cross-compile (reuse build/edgelet-linux-*)
  --skip-start      Skip VM creation/start (VM must already be running)
  --delete-vm       Delete the VM after tests complete
  --vm-name=NAME    Lima VM name (default: iofog-test)
  --arch=ARCH       Target Linux arch: arm64 | amd64 (default: auto-detect from host)
  --timeout=N       Seconds to wait for VM readiness (default: 300)
  --ci              CI mode — deletes VM on failure
```

## Hybrid cgroup v1 suite (`embedded-cgroup-v1`)

Separate from the default v2 embedded matrix. Uses **`iofog-test-v1`** and
`lima-ubuntu-v1.yaml` (`systemd.unified_cgroup_hierarchy=0`).

```bash
./test/embedded/run-all-cgroup-v1.sh
./test/embedded/run-all-cgroup-v1.sh --skip-setup --skip-build --skip-start
./test/embedded/vm-test-cgroup-v1.sh --vm-name=iofog-test-v1
```

| Item | v2 (`run-all.sh`) | v1 (`run-all-cgroup-v1.sh`) |
|------|-------------------|-----------------------------|
| VM | `iofog-test` | `iofog-test-v1` |
| Lima YAML | `lima-ubuntu.yaml` | `lima-ubuntu-v1.yaml` |
| Test script | `vm-test.sh` (full matrix) | `vm-test-cgroup-v1.sh` (bootstrap + deploy) |

Both embedded suites install with `install.sh` through `test/lima/lib/install-embedded.sh`.
See [docs/edgelet/workload-continuity.md](../../docs/edgelet/workload-continuity.md).

## Drain with a locked volume

`volume-drain.sh` runs in the embedded Lima VM after `vm-install.sh`. It deploys a microservice that ignores SIGTERM and locks a file on its private volume, and restarts `edgelet` (the shims stay). Then a leftover host process locks another file on that volume, and `edgelet runtime drain --direct` must end it, free the lock and keep the data. With `--upgrade-bin`, a second binary with a different embed hash, it then runs `install.sh --upgrade --drain` while `/run` is mounted `noexec`: the new container must get the lock.

```bash
./test/embedded/volume-drain.sh --vm-name=iofog-test
./test/embedded/volume-drain.sh --vm-name=iofog-test --upgrade-bin=/path/to/edgelet-linux-arm64
```

Unified orchestrator:

```bash
./test/run-all.sh --suite=embedded
./test/run-all.sh --suite=embedded-cgroup-v1
./test/run-all.sh --suite=nested-docker
```

### Nested Docker suite (`nested-docker`)

Runs on the **Mac host** with Docker (no Lima). Builds root `Dockerfile`, then deploy + engine-switch smokes. Each smoke **prunes its named Docker volumes** at start so stale lib/etc state from a prior failed run cannot flake the suite.

```bash
./test/embedded/run-all-nested-docker.sh
./test/embedded/run-all-nested-docker.sh --skip-build --image=edgelet:local
./test/run-all.sh --suite=nested-docker --skip-build
```

## Build pipeline

`build.sh` uses the two-layer embed pipeline:

1. `scripts/download`
2. `scripts/build-embedded`
3. `scripts/build-edgelet fat` — fat runtime → `build/bin/edgelet`
4. `scripts/package-data` — zstd tar with fat in `bin/edgelet`
5. `scripts/build-edgelet` — thin wrapper embeds tar

Output: **`build/edgelet-linux-<arch>`** — unified linux thin binary (CLI + embed + `daemon` dispatch). Systemd `edgelet daemon` lazy-extracts and execs the fat runtime from `/var/lib/edgelet/data/current/bin/edgelet`.

## Test Phases

| Phase | What is tested |
|---|---|
| 1 | Extracted embedded binaries (shims, crun, CNI plugins) |
| 2 | containerd socket, health check, `k8s.io` namespace |
| 3 | Managed + local CNI conflists written, network names, bridge names, system symlinks |
| 4 | EdgeletAPI v1 and CLI checks (`ms ls` table output, `auth whoami`, local `deploy -f`) |
| 5 | Container run, IP forwarding, crun version |
| 6 | CLI: `version`, `info` shows engine=edgelet |
| 7 | Ten restarts and a containerd crash: same containers and processes afterwards, DNS still works |
| 8 | RuntimeClass dual-shim flow (Spin + Edgelet), restart convergence, availableRuntimes, runtime-pinned workloads |
| 9 | Built-in registries (ids 1–3 immutable); tiny HF pull (`hf-internal-testing/tiny-random-gpt2`); tiny OCI pull (`ai/smollm2` 135m, ~101 MiB) |
| 10 | Catalog bind (`{bindPath}/{name}/`); unknown-name apply reject; `model rm` refuse while bound; in-place add item; bindPath recreate; container fields (cpus, memory, shm, tmpfs, sysctls, ulimits, devices, runAsGroup, supplementalGroups, read-only root) |
| 11 | Persistent `VOLUME` retain: private vs shared vs BIND; restart + `pruningFrequency` + `system prune`; `ms rm` keep; in-use `volume rm` abort; explicit reclaim |
| 12 | Knowledge HF dataset pull (`hf-internal-testing/dataset_with_data_files`); catalog bind (`{bindPath}/{name}/`); `knowledge rm` refuse while bound; in-place add; bindPath recreate; unknown-name reject; both catalogs Ready; `system prune` leaves Knowledge trees |
| 13 | Image pull failure: queued when nothing is running; a running controller stays up |

## RuntimeClass dual-shim coverage

`vm-test.sh` validates external shim activation through RuntimeClass using these artifacts (`<cpu>` is `aarch64` or `x86_64`, from the VM):

- Spin shim:
  - `https://github.com/spinframework/containerd-shim-spin/releases/download/v0.24.0/containerd-shim-spin-v2-linux-<cpu>.tar.gz`
- Edgelet WASM shim (handler **`edgelet-wasmtime`**, `io.containerd.edgelet.v2`):
  - `https://github.com/Datasance/containerd-shim-edgelet/releases/download/v0.1.1/containerd-shim-edgelet-wasm-v2-<cpu>-linux-gnu.tar.gz`

Coverage includes:

- shim binary install into `/usr/local/bin`, found after a restart of `edgelet`
- RuntimeClass validate/apply via CLI/API (sync success or async accepted + poll to terminal)
- three restarts of `edgelet` with both workloads running: the runtimes stay listed and the workloads serve again
- `availableRuntimes` visibility for class and class-local entries
- runtime-pinned local workloads running for each RuntimeClass
- RuntimeClass delete guard rejection while runtime-pinned workload exists
- RuntimeClass delete success after removing dependent workloads (sync success or async accepted + poll to terminal)
- runtime entries removed from effective runtime map after delete convergence

## Individual Scripts

```bash
# Just install prerequisites
./test/embedded/setup.sh

# Just build binaries (auto-detects Apple Silicon → linux/arm64)
./test/embedded/build.sh
./test/embedded/build.sh --arch=amd64

# Just start the VM
./test/embedded/vm-start.sh

# Just install edgelet in the VM
./test/embedded/vm-install.sh

# Just run tests (VM must already have edgelet installed)
./test/embedded/vm-test.sh

# Stop the VM (keep data)
./test/embedded/vm-stop.sh

# Stop and delete the VM
./test/embedded/vm-stop.sh --delete
```

## Using the Desktop App Instead

If the desktop app is running with the Lima VM already active, you can run
the test script against the same VM:

```bash
./test/embedded/vm-test.sh --vm-name=edgelet
```

## Connecting to the VM directly

```bash
# Open a shell
limactl shell iofog-test

# View daemon logs
limactl shell iofog-test -- sudo journalctl -fu edgelet

# Direct containerd access via ctr
limactl shell iofog-test -- sudo ctr \
    --address /run/edgelet/containerd.sock \
    --namespace k8s.io \
    images list
```

## Naming (Edgelet greenfield)

| Item | Value |
|---|---|
| Binary | `edgelet` (single multicall) |
| systemd unit | `edgelet.service`. It runs the daemon and embedded containerd |
| Data paths | `/var/lib/edgelet`, `/run/edgelet`, `/var/lib/edgelet-containerd` |
| Config | `/etc/edgelet/config.yaml` |
| `containerEngine` | `edgelet` |
| Edgelet API | `/v1/…` |
| Deploy manifests | `apiVersion: edgelet.iofog.org/v1` |

Pot controller REST remains **`/api/v3/…`** (unchanged).
