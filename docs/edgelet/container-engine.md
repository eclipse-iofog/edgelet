---
title: Edgelet container engines
description: Choose and configure Edgelet's container engine (edgelet, docker or podman), customise embedded containerd, add CDI devices and RuntimeClasses.
audience: operator
---

# Edgelet container engines

Edgelet runs workloads through one `ContainerEngine` interface (`pkg/engine/engine.go`) with three implementations: the embedded engine (`edgelet`), Docker and Podman. This page explains how to pick one, where each keeps its files, and how to customise the embedded containerd. It is for operators who run Edgelet nodes.

The `containerEngine` configuration key selects the engine. Edgelet checks the value against what the platform supports; there is no build-time choice.

## Supported engines per platform

| Platform | Binary | Allowed `containerEngine` | Default | Embedded bundle |
| --- | --- | --- | --- | --- |
| Linux | Thin binary with the fat runtime embedded | `edgelet`, `docker`, `podman` | `edgelet` | Yes, extracted when the engine is `edgelet` |
| macOS | Single binary | `docker`, `podman` | `docker` | No |
| Windows | Single binary | `docker`, `podman` | `docker` | No |

The factories are `internal/engines/factory_linux.go` and `factory_desktop.go`. An invalid pairing, such as `edgelet` on macOS, fails when the configuration is validated.

```yaml
profiles:
  production:
    containerEngine: edgelet
    containerEngineUrl: unix:///run/edgelet/containerd.sock
    pruningFrequency: 24
    watchdogEnabled: true
```

| Value | Platforms | Backend |
| --- | --- | --- |
| `edgelet` | Linux | Embedded containerd at `/run/edgelet/containerd.sock` |
| `docker` | Linux, macOS, Windows | The host's Docker, at `containerEngineUrl` (for example `unix:///var/run/docker.sock`) |
| `podman` | Linux, macOS, Windows | The host's Podman socket |

Edgelet never falls back to another engine. If Docker or Podman is configured and fails, Edgelet doesn't switch to the embedded engine.

To change the engine on a running node, see [Change the container engine](container-engine-lifecycle.md).

## How workloads are reconciled

Edgelet reconciles a workload when:

- its spec changes;
- its container starts, exits, is OOM-killed or is deleted;
- a backoff or a volume wait is due;
- a catalog item it needs becomes ready or fails.

A full compare also runs: every 5 minutes with the embedded engine, and about once a minute with Docker or Podman. In between, Edgelet looks once a minute for workloads that do not run as configured.

With the embedded engine and a healthy event stream, Edgelet doesn't inspect idle workloads on a timer. If the event stream is down, it inspects them every 5 seconds until the stream recovers. With Docker and Podman, Edgelet checks every 5 seconds whether each container is running. CPU and memory figures in status refresh about every 10 seconds.

These intervals are built in. `config.yaml` has no keys for them. For details, see the [process manager module](modules/processmanager.md).

## Embedded engine

### Files and directories

The embedded engine keeps its files apart from any Docker or Podman on the host.

| Path | Purpose |
| --- | --- |
| `/usr/local/bin/edgelet` | Thin binary (Linux): CLI and embedded bundle; the systemd entry point |
| `/var/lib/edgelet/data/current/bin/edgelet` | Fat runtime (Linux): daemon and in-process containerd |
| `/var/lib/edgelet/data/current/bin/` | Shim (`containerd-shim-runc-v2`), `crun`, the CNI multicall binary and its symlinks |
| `/var/lib/edgelet/data/current`, `/var/lib/edgelet/data/previous` | Symlinks to the active and the previous extracted bundle. Older trees are removed after an extract. |
| `/var/lib/edgelet/` | Data (`diskDirectory`). Persistent `VOLUME` data is under `volumes/data/` (private) and `volumes/shared/` (shared); see [Edgelet volumes](volumes.md). |
| `/var/lib/edgelet-containerd/` | containerd images, snapshots and CNI state |
| `/run/edgelet/containerd.sock` | containerd API socket |
| `/run/edgelet/edgelet.sock` | EdgeletAPI Unix socket |

Containers join the bridge network `edgelet0` (CIDR `172.18.0.0/16`). Their names start with `edgelet_`.

### How it starts

A production node starts with `/usr/local/bin/edgelet daemon`, the thin binary. The thin binary extracts the bundle if needed and then runs `/var/lib/edgelet/data/current/bin/edgelet daemon`, the fat binary. The fat binary runs the supervisor and containerd. Only the fat binary starts the containerd child process (`--edgelet-containerd-child`); the thin binary never does.

The extracted `bin/` directory contains:

- `containerd-shim-runc-v2`, the OCI shim;
- `crun`, the default low-level runtime;
- the CNI plugins `bridge`, `host-local`, `portmap` and `loopback`.

### Shims

A shim is the process between containerd and running containers. It keeps them running while containerd restarts. Microservices on the default runtime share four shims, which saves about 4 MiB of memory for each microservice beyond the fourth. Edgelet picks the shim from the UUID of the microservice.

The router, NATS and the Controller each have a shim of their own, because other microservices need them. WebAssembly microservices and those with another RuntimeClass have their own too.

When a shim ends unexpectedly, Edgelet starts all microservices of that shim again. The others keep running.

### Runtime directories

The usual containerd roots are:

```toml
root   = "/var/lib/edgelet-containerd/root"
state  = "/var/lib/edgelet-containerd/state"
address = "/run/edgelet/containerd.sock"
```

The CNI configuration is `/var/lib/edgelet-containerd/cni/conf/10-edgelet.conflist`.

When the daemon starts, Edgelet prepares the runtime in this order:

1. Stop orphaned containerd child processes.
2. If the host has started since the last containerd start, clear the runtime state under `/var/lib/edgelet-containerd/state`. The containers in it are gone.
3. Otherwise keep the running containers, and stop only those that the new containerd cannot take over. See [Edgelet workload continuity](workload-continuity.md#after-a-crash).

The image cache under `/var/lib/edgelet-containerd/root` is kept. When containerd fails to start twice, Edgelet stops all containers and shims, clears the runtime state and tries a last time.

### Customise containerd

Edgelet writes `/var/lib/edgelet-containerd/config.toml` at every start. Don't edit it: your changes are lost at the next start. Use drop-in files instead.

| File | Purpose | What you do with it |
| --- | --- | --- |
| `config.toml` | Generated base configuration: socket, runtimes, CNI, cgroup driver | Read it, don't edit it |
| `config.toml.lkg` | Last known good copy, used to roll back a failed reconfigure | Leave it alone |
| `config.d/*.toml` | Drop-in files that containerd merges when it loads | Put your changes here |
| `config.toml.tmpl` | Optional Go template appended when the file is generated | Only for site-specific fragments |

To add a drop-in file:

1. Create the directory:

   ```bash
   sudo mkdir -p /var/lib/edgelet-containerd/config.d
   ```

2. Add one or more `*.toml` files. For example, to set the registry configuration path:

   ```toml
   [plugins."io.containerd.cri.v1.images".registry]
     config_path = "/etc/containerd/certs.d"
   ```

3. Restart Edgelet. Microservices keep running:

   ```bash
   sudo systemctl restart edgelet
   ```

Containerd can collect the CPU and disk use of every container in the background, for tools that read CRI statistics, such as `crictl stats`. Edgelet does not use these figures and sets the period to 24 hours, because the collection costs CPU time on every node. If you need current figures from such a tool, set shorter periods in a drop-in file. The first value is a duration, the second a number of seconds:

```toml
[plugins."io.containerd.cri.v1.runtime"]
  stats_collect_period = "10s"

[plugins."io.containerd.cri.v1.images"]
  stats_collect_period = 120
```

   On OpenRC, run `rc-service edgelet restart`.

Drop-in files survive regeneration because the generated file always contains:

```toml
imports = ["/var/lib/edgelet-containerd/config.d/*.toml"]
```

Some settings must stay as they are:

- Don't change `root`, `state` or the gRPC socket path. Edgelet and CRI depend on the defaults under `/var/lib/edgelet-containerd/` and `/run/edgelet/containerd.sock`.
- Don't set `SystemdCgroup = true` for crun. Edgelet always uses the cgroupfs backend for crun, and enabling systemd cgroups breaks pod sandbox creation on systemd hosts. See [Troubleshoot Edgelet](troubleshooting.md).
- For the cgroup driver and the fields you can override, see [Edgelet cgroups](cgroups.md).

For site-specific TOML that must be merged at render time, you can place a Go `text/template` at `/var/lib/edgelet-containerd/config.toml.tmpl`. Use `config.d/` unless you need this.

### CDI devices for GPUs and accelerators

The [Container Device Interface (CDI)](https://tags.cncf.io/container-device-interface) adds vendor devices, such as GPUs and NPUs, to a container's OCI configuration. Edgelet turns CDI on in the generated containerd configuration (`enable_cdi = true`). containerd reads specs from `/etc/cdi` (static) and `/var/run/cdi` (dynamic). Edgelet doesn't ship CDI specs; install them on the host, for example with the NVIDIA Container Toolkit and `nvidia-ctk cdi generate`.

To prepare a host for the embedded engine:

1. Install the vendor toolkit, and generate or copy CDI specs into `/etc/cdi` or `/var/run/cdi`.
2. Check that the specs are there and CDI is on:

   ```bash
   ls /etc/cdi /var/run/cdi
   grep enable_cdi /var/lib/edgelet-containerd/config.toml
   ```

3. Optionally, add more spec directories with a `config.d` file, then restart Edgelet:

   ```toml
   [plugins."io.containerd.cri.v1.runtime"]
     cdi_spec_dirs = ["/etc/cdi", "/var/run/cdi", "/opt/vendor/cdi"]
   ```

Discovery and injection are separate:

| Field | Meaning |
| --- | --- |
| `availableCdiDevices` in node and local status | The fully qualified device names found on the host, unique and sorted (for example `nvidia.com/gpu=0`). The `edgelet` engine on Linux scans `/etc/cdi`, `/var/run/cdi` and any extra `cdi_spec_dirs` from `config.d`. Docker, Podman and desktop platforms report `[]`. |
| `cdiDevices` on a microservice | Which of those devices to add to this workload |

A device that is discovered isn't attached until a microservice lists it in `cdiDevices`. The Controller and local deploys use the same field:

```yaml
spec:
  container:
    cdiDevices:
      - nvidia.com/gpu=all          # use the names from your vendor's specs
      - docker.com/gpu=webgpu       # another vendor's format
```

Edgelet passes `cdiDevices` to CRI `CDIDevices` on the embedded engine, and to a Docker `DeviceRequest` with `driver: cdi` when `containerEngine` is `docker`. Podman doesn't support `cdiDevices`.

`supplementalGroups` is a list of numeric host group IDs for the workload. A non-root process uses it to join the group that owns a device node, which a raw `/dev` bind (`devices`) needs. A CDI spec can add its own group IDs; that is separate from `supplementalGroups`. Group names are rejected, and the number is the host's group, not a group of the same name in the image. `runAsGroup` stays the primary group. Leaving the field out changes nothing. Changing the list recreates the workload.

There are two ways to use NVIDIA devices:

| Mechanism | Purpose |
| --- | --- |
| `cdiDevices` on the microservice | Which CDI devices to add to this workload |
| `spec.container.runtime: nvidia-cdi` | Run the workload with the `nvidia-cdi` OCI runtime. Needs `nvidia-container-runtime.cdi` on `PATH`; see [RuntimeClass](#runtimeclass). |

The default runtime is `crun`, and CDI injection usually works with it when the specs exist and the devices are listed in `cdiDevices`. Set `runtime: nvidia-cdi` only when you need NVIDIA's CDI-aware runtime.

For every container field, see the [Edgelet manifest reference](manifest-reference.md#speccontainer-common-fields) and the example [microservice.yaml](examples/microservice.yaml).

### Registry TLS for image pulls

The `edgelet` engine applies a registry's `ca` (extra PEM certificates, on top of the system CAs) and `insecure` (`http://` and no TLS verification) when it pulls images. Model and Knowledge pulls follow the same rules.

Docker and Podman pull with their own daemon's credentials and settings. They ignore a registry's `ca` and `insecure`.

## Docker and Podman

With `docker` or `podman`, Edgelet connects to the engine on the host. Both engines run the image's own `HEALTHCHECK`; Edgelet's own healthcheck runner works only with the `edgelet` engine.

On Linux, order the units with `After=docker.service` (or the Podman equivalent) when the node depends on an external engine at boot. The daemon retries the socket before it reports the engine as ready.

`edgelet ms start`, `stop` and `restart` can behave differently per engine. The [EdgeletAPI v1 OpenAPI specification](edgelet-api-v1-openapi.yaml) notes the differences.

When a Docker or Podman container isn't running and healthy, its status shows crash text such as `exitCode=N oomKilled=true|false`, plus `error=<engine error>` when the engine set one. The embedded engine shows `CRI reason=… exitCode=… message=…`. The text stays in `errorMessage` until the container has run for 30 seconds without interruption; after that it stays in `lastError` only. A crash loop is recreated with a backoff from 10 seconds to 5 minutes. `STUCK_IN_RESTART` means too many restarts within 10 minutes. See [Troubleshoot Edgelet](troubleshooting.md#microservice-crash--restart-loop).

### Podman field coverage

Podman uses the same Docker `HostConfig` mapping as `containerEngine: docker`. That covers catalog binds, entrypoint, commands, `workingDir`, `runAsGroup`, `supplementalGroups`, read-only root, tmpfs, shm, CPUs, memory reservation and swap, sysctls, ulimits and `/dev` devices. Inspect shows what the Podman API stored; Edgelet doesn't fill in fields that inspect leaves out.

| Field | With Podman |
| --- | --- |
| Catalog bind, process, resources, sysctls, ulimits, devices | Sent as Docker `HostConfig`, as with Docker |
| `supplementalGroups` | Sent as Docker `GroupAdd` |
| `cdiDevices` | Not supported |
| Engine recreate | Uses the stored apply snapshot: bind path and catalog permissions, not catalog membership |

## RuntimeClass

RuntimeClasses work with the `edgelet` engine only. You add one with a local deploy manifest, or the Controller attaches one to the node:

- `apiVersion: edgelet.iofog.org/v1`
- `kind: RuntimeClass`
- fields `metadata.name` and `handler`

Each `metadata.name` registers one runtime handler. Its `source` is `local` (applied through the CLI or API) or `managed` (from the Controller). While the node is provisioned, a managed class owns its name, and a local apply with that name is rejected. Docker and Podman ignore RuntimeClasses from the Controller, and report `runtimeClasses` as `[]`.

Handlers from the built-in catalog (`spin`, `edgelet-wasmtime`, `wasmtime`, `wasmedge`, `nvidia-cdi` and others) are applied without a restart. A handler outside the catalog can restart the data plane. Edgelet refuses to delete a class while a microservice uses it.

Node and local status show two lists:

- `availableRuntimes`: handler names found on the host, including catalog handlers that aren't applied.
- `runtimeClasses`: applied classes only, as `{ name, handler, source }`, sorted by name.

The CNI network scope (`managed` or `local`) comes from the workload policy, not from extra handler variants.

Catalog handlers are available when their shim binary is on `PATH`. For example, `edgelet-wasmtime` (runtime type `io.containerd.edgelet.v2`) looks for `containerd-shim-edgelet-v2`; `wasmtime` and `wasmedge` look for their upstream shims. The full list is in `pkg/containerd/runtime_catalog.go`.

An example WASM RuntimeClass:

```yaml
apiVersion: edgelet.iofog.org/v1
kind: RuntimeClass
metadata:
  name: edgelet-wasmtime
handler: edgelet-wasmtime
```

To use it, set `spec.container.runtime: edgelet-wasmtime` on the microservice. The value is the class's `metadata.name`, not a `containerEngine`.

Apply it with the CLI:

```bash
edgelet deploy -f runtimeclass.yaml
edgelet deploy -f runtimeclass.yaml --dry-run
```

With `docker` or `podman`, the apply fails with:

```text
Error[INVALID_ARGUMENT]: runtimeclass is supported only when containerEngine=edgelet
```

For the API routes and RBAC, see [EdgeletAPI v1 RBAC resources](edgelet-api-v1-rbac-resources.md).

## Restart containerd and upgrade shims

Embedded containerd runs in the `edgelet` service. A restart of the service restarts containerd, and microservices keep running:

```bash
sudo systemctl restart edgelet
sudo journalctl -u edgelet -n 50 --no-pager   # look for "Embedded containerd is ready"
```

On OpenRC, run `rc-service edgelet restart`.

To upgrade shims without reconfiguring Edgelet:

1. Run `systemctl stop edgelet`. Microservices keep running.
2. Copy the new shim binaries into the active bundle's `bin/` directory.
3. Run `systemctl start edgelet`.

A running microservice keeps its old shim until it is created again. Old and new shims can run side by side until then.

Catalog runtimes registered in `/var/lib/edgelet-containerd/config.toml` pick up new shims on `PATH` only after this restart.

If Edgelet crash-loops with `rename extracted bundle: file exists` or repeated `Preparing data dir`, see [Troubleshoot Edgelet](troubleshooting.md#embed-bundle--data-plane-restart). To recover orphan shims after a failed stop, see [Troubleshoot Edgelet](troubleshooting.md#catalog-runtime--orphan-shims-after-data-plane-restart).

## ContainerEngine interface

Every engine implements pull, create, start, stop and remove, image management, exec sessions, drift detection and network setup. The optional `HealthcheckEngine` interface (`ExecWithExitCode`) is implemented by the `edgelet` engine only.

| Engine | Package |
| --- | --- |
| `edgelet` | `pkg/engine/edgelet/` |
| `docker` | `pkg/engine/docker/` |
| `podman` | `pkg/engine/podman/` |

The in-process containerd service is in `pkg/containerd/`.

## Related pages

- [Edgelet DNS](dns.md): bridge DNS for all engines
- [Edgelet workload metadata](workload-metadata.md): labels and environment variables
- [Change the container engine](container-engine-lifecycle.md): cold and warm reload, when a restart is needed
