# Contributing to Edgelet

Thank you for contributing to **Edgelet** (`github.com/eclipse-iofog/edgelet`) — the greenfield edge runtime and PoT node agent. This repository is **not** a Java parity port; all source lives at the repository root.

## Branch workflow

1. Fork [github.com/eclipse-iofog/edgelet](https://github.com/eclipse-iofog/edgelet).
2. Clone your fork and create a feature branch from **`develop`**.
3. Make focused changes with tests where behavior is non-obvious.
4. Run the gates below before opening a pull request.
5. Open a PR against **`develop`** with a clear description and test notes.

## Required gates

Run these from the repository root:

```bash
make fmt
make lint              # golangci-lint — zero issues required
make security-code     # gosec on ./cmd ./internal ./pkg
make vulncheck         # govulncheck + go mod verify
make test-unit
make cli-docs-check    # if CLI commands or help text changed
make cli-help-check
```

Full CI parity on macOS (Linux embed tests inside Docker):

```bash
make ci-docker
```

Optional concurrency audit (slow; requires CGO on host):

```bash
make test-race              # !linux pass on desktop; all three passes on Linux host
make test-linux-race        # full tree in Linux Docker (recommended on macOS)
make test-linux-race-amd64  # explicit arch
```

Embedded integration tests (Lima VM): [test/embedded/README.md](test/embedded/README.md).

For changes in `kube/` (edgelet-kube), run its own targets. `make quality-linux-kube` runs vet and lint in Docker on macOS:

```bash
make vet-kube
make lint-kube
make vulncheck-kube
make test-linux-kube   # tests in Linux Docker
```

Its tests in a Lima VM: [test/edgelet-kube/README.md](test/edgelet-kube/README.md).

## Build tools

| Tool | Version | Notes |
| --- | --- | --- |
| Go | The version in `go.mod` | `kube/` has its own `go.mod` |
| Make | any | GNU Make |
| Docker | 26.1+ | For the release builds on macOS and the Linux checks in Docker |
| golangci-lint | The version in the `Makefile` | `make lint` installs it |

On Linux, `scripts/install-embed-build-deps` installs the C toolchain for one architecture with `apt`:

```bash
sudo TARGETARCH=amd64 ./scripts/install-embed-build-deps
```

## Build Edgelet

Linux binaries are thin wrappers that embed a zstd runtime bundle. The macOS and Windows binaries have no embedded runtime.

```bash
make build                    # for this host
make build-linux-amd64        # runtime bundle and thin binary; also arm64, arm, riscv64
make build-desktop-darwin     # macOS, amd64 and arm64
make build-desktop-windows    # Windows, amd64
```

To build all seven release binaries, run the release script. On macOS it uses Docker:

```bash
./test/release/build-all.sh   # or: make build-release-matrix
```

On macOS, don't use `make build-all-archs`. It needs native Linux cross-toolchains. After changing `scripts/install-embed-build-deps`, rebuild the CI images:

```bash
RELEASE_FRESH_CI_IMAGE=1 ./test/release/build-all.sh
```

To build edgelet-kube, see [Build from source](kube/README.md#build-from-source).

## Develop on macOS

The macOS build uses an external engine: Docker Desktop, Podman Machine, or OrbStack.

```bash
make install-dev start-dev
export SNAP_COMMON=$(pwd)/dev
edgelet system status
tail -f dev/var/log/edgelet/daemon-startup.log
make stop-dev
```

## Code style

- Follow standard Go formatting (`go fmt` / `make fmt`).
- Run `go vet` and `make lint` before submitting.
- Use clear names; comment exported APIs and non-obvious logic.
- Keep functions focused; match existing package layout under `cmd/`, `internal/`, `pkg/`.

## Testing

- Add or extend tests for new behavior.
- Prefer table-driven unit tests in the same package or `_test` package as surrounding code.
- Do not rely on Controller or cloud services for unit tests.

## Pull requests

1. If your change is user-facing, add an entry under `[Unreleased]`: in [CHANGELOG.md](CHANGELOG.md) for Edgelet, in [kube/CHANGELOG.md](kube/CHANGELOG.md) for edgelet-kube, and in both when it changes both. The release page of a version shows its section. Release prep renames `[Unreleased]` to the version.
2. Update operator docs under `docs/edgelet/` or `docs/cli/` when CLI or install behavior changes.
3. Regenerate CLI docs when Cobra commands change: `make cli-docs`.
4. Regenerate the SBOM files of both products when a dependency, a Helm chart, or an image pin changes: `make sbom`.
5. Ensure all required gates pass locally or in CI.

## Security

Report vulnerabilities per [SECURITY.md](SECURITY.md) — do not file public issues for exploitable findings.

## Questions

Open a GitHub issue for bugs and feature discussion, or contact the maintainers listed in the repository.
