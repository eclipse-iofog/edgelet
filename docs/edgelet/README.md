---
title: Edgelet reference
description: "Reference for Edgelet, the Eclipse ioFog node agent and container runtime: install, configure, run workloads, use the EdgeletAPI and debug nodes."
audience: operator
---

# Edgelet reference

Edgelet is the node agent and container runtime of Eclipse ioFog. One binary runs the agent and the container runtime: embedded containerd and crun, CRI, a CNI bridge and a DNS resolver. It runs standalone or joined to a Controller.

These pages are for operators who install and run Edgelet nodes, and for developers who build on the EdgeletAPI. Start with [Edgelet architecture](architecture.md) for the big picture, or [Install Edgelet](installation.md) to set up a node.

## Install and run

| Page | What it covers |
| --- | --- |
| [Edgelet architecture](architecture.md) | Thin and fat binaries, runtime modules, EdgeletAPI and Controller link |
| [Install Edgelet](installation.md) | `install.sh`, upgrades and rollbacks, Controller-driven upgrades |
| [Deploy Edgelet in production](deployment.md) | Node layout, engine choice, systemd, provisioning |
| [Edgelet configuration reference](config.md) | Every `config.yaml` key, the CLI and API, sync with the Controller |
| [Edgelet init systems](init-systems.md) | systemd, procd, OpenRC and the other supported init systems |
| [Edgelet persistence](persistence.md) | SQLite backup and restore, schema upgrades, secrets at rest |
| [Edgelet logging](logging.md) | Structured events, log levels, journald queries |
| [Troubleshoot Edgelet](troubleshooting.md) | Daemon, containerd, auth, CLI, volume locks, crash loops |

## Runtime and workloads

| Page | What it covers |
| --- | --- |
| [Edgelet container engines](container-engine.md) | `edgelet`, `docker` and `podman` engines, CNI, RuntimeClass, containerd drop-ins, CDI |
| [Change the container engine](container-engine-lifecycle.md) | What happens when `containerEngine` changes on a running node |
| [Edgelet cgroups](cgroups.md) | cgroup driver and the settings you can override |
| [Edgelet container security](container-security.md) | seccomp, AppArmor and SELinux for microservices |
| [Edgelet DNS](dns.md) | Bridge DNS, the embedded resolver, Docker and Podman aliases |
| [Edgelet workload metadata](workload-metadata.md) | Container labels and the `EDGELET_*` environment variables |
| [Edgelet workload continuity](workload-continuity.md) | What happens to workloads across restarts, upgrades and engine changes |
| [Edgelet volumes](volumes.md) | Private and shared `VOLUME` data, `BIND`, reclaim |
| [Edgelet exec sessions](exec-sessions.md) | Several exec sessions per microservice, from the CLI or the Controller |
| [Edgelet manifest reference](manifest-reference.md) | `Microservice`, `Registry`, `Model`, `Knowledge`, `RuntimeClass` and `ControlPlane` YAML |
| [Edgelet model artifacts](models.md) | Model pull, catalog bind, prune, layout on disk |
| [Edgelet Knowledge artifacts](knowledge.md) | Knowledge pull, catalog bind, prune, layout on disk |
| [Publish models and Knowledge as OCI artifacts](oci-artifacts.md) | Package and push artifacts with ORAS and other tools |
| [Run a Controller on an Edgelet node](control-plane.md) | The `ControlPlane` manifest, registration, restart and delete |

Example manifests are in the [examples folder](examples/).

## Security

| Page | What it covers |
| --- | --- |
| [Edge Guard hardware attestation](edgeguard.md) | Hardware fingerprint, what a change does, how to recover |
| [EdgeletAPI v1 RBAC resources](edgelet-api-v1-rbac-resources.md) | The resource and verb each API route needs |

## EdgeletAPI

| Page | What it covers |
| --- | --- |
| [EdgeletAPI v1 guide](edgelet-api-v1.md) | Transport, authentication, errors and route behaviour |
| [EdgeletAPI v1 OpenAPI specification](edgelet-api-v1-openapi.yaml) | Every route and schema, in OpenAPI 3.1 |

## Internals

| Page | What it covers |
| --- | --- |
| [Edgelet runtime modules](modules/README.md) | One page per module inside the daemon, and their start order |

## Migration

<!-- docs-lint-disable-next-line G3 -->
If you used the Java-based ioFog Agent before Edgelet, see [Migrate from the ioFog Agent CLI](migration-from-iofog-agent-cli.md) for each old command and its `edgelet` equivalent.

## CLI reference

The CLI reference is generated from the code:

- [CLI overview](../cli/README.md)
- [JSON and YAML output shapes](../cli/output-schemas.md)
- [One page per command](../cli/generated/)

## Legal

Edgelet is licensed under the Eclipse Public License 2.0. See the [LICENSE](../../LICENSE), [NOTICE](../../NOTICE) and [MAINTAINERS](../../MAINTAINERS) files.
