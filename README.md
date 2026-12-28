# Edgelet

[![CI](https://github.com/eclipse-iofog/edgelet/actions/workflows/ci.yml/badge.svg)](https://github.com/eclipse-iofog/edgelet/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/eclipse-iofog/edgelet?filter=v*)](https://github.com/eclipse-iofog/edgelet/releases/latest)
[![License](https://img.shields.io/badge/license-EPL--2.0-blue)](LICENSE)
[![OpenSSF Best Practices](https://www.bestpractices.dev/projects/13141/badge)](https://www.bestpractices.dev/projects/13141)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/eclipse-iofog/edgelet/badge)](https://scorecard.dev/viewer/?uri=github.com/eclipse-iofog/edgelet)

**Run containers at the edge, on one device or on a fleet.**

This repository has two products for hosts outside the data center. Each is one binary that brings its own container runtime on Linux.

| | **Edgelet** | **[Edgelet Kube](kube/README.md)** |
| --- | --- | --- |
| What it is | Node agent and container runtime for [Eclipse ioFog](https://github.com/eclipse-iofog) and [Datasance PoT](https://github.com/Datasance) | Single-node Kubernetes distribution |
| Choose it for | Devices and gateways, alone or as a fleet under one Controller | One server at a branch or site that should run Kubernetes workloads |
| You deploy with | Edgelet manifests, or the Controller | `kubectl`, Helm charts, Kubernetes manifests |
| Runs on | Linux. macOS and Windows for development, with Docker or Podman | Linux |
| Status | Released | Release candidate, no final release yet |
| Release tags | `v*` | `edgelet-kube-v*` |
| Changes | [CHANGELOG.md](CHANGELOG.md) | [kube/CHANGELOG.md](kube/CHANGELOG.md) |

They are separate: each has its own service and data directory, and Edgelet Kube does not connect to a Controller.

The upstream repository is [eclipse-iofog/edgelet](https://github.com/eclipse-iofog/edgelet). [Datasance/edgelet](https://github.com/Datasance/edgelet) is the Datasance distribution, built from the same code. To install from it, use its `install.sh`, which downloads from the repository that published it.

## Quick start: Edgelet

```sh
curl -fsSLO https://github.com/eclipse-iofog/edgelet/releases/latest/download/install.sh
sudo sh install.sh
sudo edgelet system status
```

Save a microservice manifest as `hello.yaml`:

```yaml
apiVersion: edgelet.iofog.org/v1
kind: Microservice
metadata:
  name: hello
spec:
  image: library/nginx:alpine
  registry: 1   # Docker Hub, see: edgelet registry ls
  container:
    ports:
      - internal: 80
        external: 8080
```

Then run it:

```sh
sudo edgelet deploy -f hello.yaml
sudo edgelet ms ls
curl http://localhost:8080
```

Or connect the node to a Controller:

```sh
sudo edgelet config --a <controller-url>
sudo edgelet provision <key>
```

See [Install Edgelet](docs/edgelet/installation.md), the [example manifests](docs/edgelet/examples) and the [Edgelet reference](docs/edgelet/README.md).

## Quick start: Edgelet Kube

Build the binary first, see [Build from source](kube/README.md#build-from-source). Then:

```sh
sudo sh kube/scripts/install.sh --bin-path=kube/build/edgelet-kube
sudo edgelet-kube kubectl get nodes
```

See the [Edgelet Kube README](kube/README.md) and [Install Edgelet Kube](docs/edgelet-kube/installation.md).

## Documentation

| Topic | Page |
| --- | --- |
| How Edgelet is built | [Architecture](docs/edgelet/architecture.md) |
| Platforms, install paths, upgrades, container images | [Install Edgelet](docs/edgelet/installation.md) |
| Settings | [Configuration reference](docs/edgelet/config.md) |
| Embedded engine, Docker and Podman | [Container engines](docs/edgelet/container-engine.md) |
| Commands | [CLI reference](docs/cli/README.md) |
| Local API of the node | [EdgeletAPI guide](docs/edgelet/edgelet-api-v1.md) |
| Install, run and use Edgelet Kube | [Edgelet Kube reference](docs/edgelet-kube/README.md) |

## Contributing

[CONTRIBUTING.md](CONTRIBUTING.md) shows how to build and test both products. Report a problem in the [issues](https://github.com/eclipse-iofog/edgelet/issues), and a security problem as described in [SECURITY.md](SECURITY.md). [SBOM.md](SBOM.md) lists the dependencies of Edgelet, and [kube/SBOM.md](kube/SBOM.md) those of Edgelet Kube.

## License

[EPL-2.0](LICENSE)
