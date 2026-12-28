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
├── vm-test.sh              # Runs the cases against the VM; --case=NAME runs one
├── cases/                  # One file per case
├── vm-test-cgroup-v1.sh    # Hybrid v1 gate: host probe, status, deploy smoke
├── volume-drain.sh         # Drain with a locked persistent volume; upgrade with --drain
├── vm-stop.sh              # Stop (and optionally delete) the VM
├── lima-ubuntu.yaml        # Lima VM definition (Ubuntu 24.04, cgroups v2, overlayfs)
├── lima-ubuntu-v1.yaml     # Lima VM definition (hybrid cgroup v1)
└── lib/
    ├── log.sh              # Shared colour logging + assert helpers
    ├── dns-workloads.sh    # Two microservices for the network and restart cases
    └── cgroup-v1-host.sh   # cgroup_v1_hybrid_host_ready (shared with vm-test-cgroup-v1.sh)
```

## Quick Start

```bash
# From the repository root:

# Full pipeline (first run ~5-10 minutes including VM boot + image pull):
./test/embedded/run-all.sh

# On subsequent runs (VM already running, binaries already built):
./test/embedded/run-all.sh --skip-setup --skip-build --skip-start
# or just rerun the test script directly, with all cases or some:
./test/embedded/vm-test.sh
./test/embedded/vm-test.sh --case=network,restart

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
| Test script | `vm-test.sh` (all cases) | `vm-test-cgroup-v1.sh` (bootstrap + deploy) |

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

## Test cases

`vm-test.sh` runs these in this order. Each case is a file in `cases/` and can run on its own with `--case`.

| Case | What is tested |
|---|---|
| `engine` | One service with containerd as its child, the service cgroup, engine ready, cgroup status, IP forwarding, `version` and `info` |
| `network` | Local `deploy -f`, `ms ls`, `auth whoami`, bridge addresses, DNS between microservices, DNS status and metrics, DNS without an upstream server |
| `restart` | Ten restarts and a containerd crash: same containers and processes afterwards, DNS still works |
| `webassembly` | RuntimeClass with the Spin and Edgelet shims, workloads pinned to a runtime, three restarts, `availableRuntimes`. Needs github.com and ghcr.io |
| `registries` | Built-in registries (ids 1–3) can't be changed or removed; a user registry can |
| `models` | Tiny models from Hugging Face (`hf-internal-testing/tiny-random-gpt2`) and Docker Hub (`ai/smollm2`, about 101 MiB); models in a microservice (`{bindPath}/{name}/`): unknown name refused, `model rm` refused while in use, a new item without a new container, a new container after a `bindPath` change; container fields (CPU, memory, shm, tmpfs, sysctls, ulimits, devices, user and groups, read-only root) |
| `volumes` | Private, shared and bind volumes: kept after a restart, prune and `ms rm`; removal refused while in use; removed on request |
| `knowledge` | Tiny datasets from Hugging Face (`hf-internal-testing/dataset_with_data_files`): the same checks as for models, both catalogs in one microservice, `system prune` keeps knowledge |
| `image-pull` | A missing image: a new microservice stays queued, a running controller stays up. Shared with [`test/image-pull-failure`](../image-pull-failure/README.md) |

The cases check what a user sees, not which files Edgelet unpacks or writes. `volumes` removes the microservices of the other cases.

## RuntimeClass dual-shim coverage

The `webassembly` case validates external shim activation through RuntimeClass using these artifacts (`<cpu>` is `aarch64` or `x86_64`, from the VM):

- Spin shim:
  - `https://github.com/spinframework/containerd-shim-spin/releases/download/v0.24.0/containerd-shim-spin-v2-linux-<cpu>.tar.gz`
- Edgelet WASM shim (handler **`edgelet-wasmtime`**, `io.containerd.edgelet.v2`):
  - `https://github.com/Datasance/containerd-shim-edgelet/releases/download/v0.1.1/containerd-shim-edgelet-wasm-v2-<cpu>-linux-gnu.tar.gz`

Coverage includes:

- shim binary install into `/usr/local/bin`, found after a restart of `edgelet`
- RuntimeClass validate/apply via CLI/API (sync success or async accepted + poll to terminal)
- three restarts of `edgelet` with both workloads running: the runtimes stay listed and the workloads serve again
- `availableRuntimes` lists both runtimes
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
