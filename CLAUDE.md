# Edgelet

Edgelet (`github.com/eclipse-iofog/edgelet`) is the edge runtime and node agent for Eclipse ioFog and Datasance PoT. One binary is both the node agent and the container runtime: embedded containerd and crun, CRI, CNI bridge and DNS resolver. It runs standalone or joined to a Controller.

`kube/` is a separate Go module, `github.com/eclipse-iofog/edgelet-kube`: a single-node Kubernetes distribution. It has its own binary, data directory and service, does not speak the controller protocol, and has release candidates only.

## Layout

```
cmd/edgelet/           CLI and daemon entry point
cmd/edgelet-server/    server bootstrap
internal/              agent packages: supervisor, fieldagent, statusreporter, engines,
                       runtimeapi, modelpull, modelcatalog, knowledgecatalog, edgeguard,
                       network, dnsresolver, volumemount, pruning, store, ...
pkg/                   reusable packages: containerd, engine, imageref, untar, ...
kube/                  edgelet-kube module (separate go.mod)
docs/edgelet/          operator docs
docs/cli/              CLI docs; docs/cli/generated is generated
test/                  integration, embedded (Lima), release and lifecycle tests
packaging/, install.sh install and packaging inputs
```

## Build

- Go version: the one in `go.mod`. Don't change it in a feature change.
- Linux release binaries are thin wrappers with an embedded zstd runtime bundle: `make deps`, then `make build-edgelet-linux ARCH=<arch>`.
- On macOS, `make build-all-archs` fails without Linux cross-toolchains. Use `make build-release-matrix` (Docker based) instead.
- Desktop development on macOS: `make install-dev start-dev` (Docker Desktop, Podman Machine or OrbStack).

## Required gates

Run before proposing a change, from the repository root:

```
make fmt
make lint            # golangci-lint, zero issues
make security-code   # gosec on ./cmd ./internal ./pkg
make vulncheck       # govulncheck + go mod verify
make test-unit
make cli-docs-check  # when CLI commands or help text change
make cli-help-check
```

`make ci-docker` runs the Linux CI gate in Docker; use it on macOS. Race and deadlock passes (`test-race`, `test-linux-race`, `test-lifecycle-race`, `test-deadlock`) are slow: run them for changes to lifecycle, supervisor or concurrency code. For `kube/`, use its own targets (`vet-kube`, `lint-kube`, `vulncheck-kube`, `quality-linux-kube`).

## Rules

- Branch from `develop`; pull requests target `develop`.
- Unit tests never depend on a running Controller or cloud service. Prefer table-driven tests next to the code.
- When Cobra commands change, run `make cli-docs` and commit the generated docs.
- When install behaviour changes, update `install.sh` through `make install-scripts`, never by hand, and update `docs/edgelet/`.
- When dependencies change, run `make sbom` and commit `SBOM.md`, `sbom.cdx.json`, `sbom.spdx.json` and `LICENSE-3RD-PARTY.md`. Edgelet has them in the root, edgelet-kube in `kube/`. The files in `kube/` also change with the Helm charts and the image list.
- User-facing changes get a changelog entry under `[Unreleased]`, in Keep a Changelog style: `CHANGELOG.md` for Edgelet, `kube/CHANGELOG.md` for edgelet-kube, both files when both products change. Write each entry as plain sentences about behaviour: what happens now, in which case. Bold the area name (`**Image pull:**`).
- The release page of a tag shows its changelog section (`scripts/release-notes.sh`). Before a final tag, rename `[Unreleased]` to its version, for example `[v1.2.0]` or `[v1.37.2+edgelet1]`, and add an empty `[Unreleased]` above it. Without that section, the release stops before it builds anything. A release candidate needs no section: it shows the section of its final version, or `[Unreleased]`.
- Vulnerability bumps name the advisory IDs (GO-…, GHSA-…) in the changelog.
- Edge Guard, provisioning and deprovisioning code can take a node out of its cluster. Treat changes there as high risk and add tests for the failure cases.
- Comments and docs stay in product terms. Don't put distribution-specific names in code; the Datasance and ioFog flavours differ by build settings only.

## Security

Report vulnerabilities as described in `SECURITY.md`. Never put exploit details in public issues, commits or pull requests.
