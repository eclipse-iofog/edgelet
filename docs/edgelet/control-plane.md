---
title: Run a Controller on an Edgelet node
description: Deploy, register, restart and delete a local Controller on an Edgelet node with a ControlPlane manifest, and see how each field maps to the container.
audience: operator
---

# Run a Controller on an Edgelet node

Edgelet can run one Controller container on its own node. You deploy it with a `kind: ControlPlane` manifest. This page covers the rollout order, the manifest, how each field reaches the container, and how to inspect, restart and delete the deployment. It is for operators who run a Controller at the edge.

Edgelet doesn't install a Controller by default. A node can also point `controllerUrl` at a remote Controller and never run one locally.

## Rules

- A node runs at most one Controller deployment. SQLite holds it as a single row (`system_control_plane`).
- The Controller reconciles before the managed microservices. If someone removes the container by hand (for example with `docker rm`) while the row exists, Edgelet recreates it.
- Only `edgelet controlplane delete` (or `DELETE /v1/system/controlplane`) removes the deployment and its private database and log volumes under `{diskDirectory}/volumes/data/{controller-uuid}/`. A restart keeps them.
- Controller volumes are always private, never `scope: shared`, and `--purge-volumes` never removes them.

## Roll out a Controller on the node

Use this order when the Controller runs on the same Edgelet node that it manages (a system node):

1. Deploy the ControlPlane: `edgelet deploy -f controlplane.yaml`. Wait until `edgelet controlplane get` shows `runtimeState: running`. Edgelet doesn't change `controllerUrl` in its configuration for you.
2. Check that the Controller listens on host port `51121` (the API, by default) and that the console answers on host port `80`, which maps to the container's console port (`8008` by default).
3. In the Controller (console or API), create a node with `isSystem: true` and generate a provisioning key for it.
4. On Edgelet, set `controllerUrl` to the Controller API address the node should use, with matching TLS and trust settings. Then run `edgelet provision <key>`.

After provisioning, and only while the local Controller container is running, Edgelet registers the container with the Controller; see [Register the Controller microservice](#register-the-controller-microservice). The node must be a system node: registration uses the node's token and fails with `403` on other nodes.

A remote Controller without a local ControlPlane is a valid setup. Registration and the microservice list merge described below apply only when a local ControlPlane exists.

## The ControlPlane manifest

| Field | Value |
| --- | --- |
| `apiVersion` | `edgelet.iofog.org/v1` (required) |
| `kind` | `ControlPlane` (required) |
| `metadata.name` | Required. A DNS-1123 label of up to 63 characters. Sets `CONTROLLER_NAME` and the bridge DNS name. It isn't the name in the Controller's microservice list; see [Register the Controller microservice](#register-the-controller-microservice). |
| `metadata.namespace` | Optional. Empty means `default`. Sets `CONTROLLER_NAMESPACE` and the bridge DNS name. |
| `metadata.labels` | Not allowed. Validation rejects any labels. |

Applying the manifest again updates the image, environment and related fields on the same `controllerUuid`. To change `metadata.name` or `metadata.namespace`, delete the deployment first.

Validation requires:

- `spec.controller.image`;
- `spec.auth.mode`, either `embedded` or `external`;
- with `embedded`: `spec.auth.bootstrap.username` and `spec.auth.bootstrap.password`. The password needs at least 12 characters, one upper-case letter and one special character;
- with `external`: `spec.auth.issuerUrl`, `spec.auth.client.id` and `spec.auth.client.secret`.

`spec.auth.issuerCa` is optional. It holds a PEM CA certificate or bundle, in standard base64. Edgelet passes it as `OIDC_ISSUER_TLS_BASE64_CA`, so the Controller trusts an external HTTPS issuer signed by a private CA while keeping certificate checks on. The Controller image must read that variable. In `embedded` mode the field is accepted and the Controller ignores it.

These keys are rejected: `spec.siteCA`, `spec.localCA`, and legacy keys such as `auth.url`, `ecnViewer*`, `spec.https` and the old Keycloak fields. Import site and local CA material through the Controller's REST API after the deploy.

The annotated example is [controlplane.yaml](examples/controlplane.yaml).

## How Edgelet applies the manifest

```mermaid
sequenceDiagram
  participant Op as Operator
  participant CLI as edgelet deploy
  participant API as EdgeletAPI
  participant DB as SQLite system_control_plane
  participant PM as Process manager
  participant ENG as Container engine

  Op->>CLI: deploy -f controlplane.yaml
  CLI->>API: POST /v1/deploy/controlplane:apply
  API->>API: ParseControlPlaneManifest + Validate
  API->>DB: Upsert row (manifest YAML, generation)
  API->>PM: SyncApplyControlPlaneDeployment
  PM->>PM: buildControlPlaneLaunchSpec
  PM->>ENG: LaunchLocalMicroservice (pull if needed)
  ENG-->>PM: container id
  PM->>DB: runtimeState running, observedGeneration
  CLI->>API: poll apply status / controlplane get
```

The first apply creates the deployment with a new random `controllerUuid` and `generation` 1. A later apply keeps the `controllerUuid` and increments `generation`. Its `metadata.name` and `metadata.namespace` must match the existing row, or the apply fails.

The apply is asynchronous. The CLI gets `202`, then polls until the operation finishes:

| Setting | Value |
| --- | --- |
| Total poll time | 15 minutes |
| Each status request | 60 seconds |
| Override | `edgelet --timeout` sets the total |

If the CLI times out, the daemon can still be pulling or starting the image. Check with `edgelet controlplane get`, or poll `GET /v1/deploy/controlplane:apply/{operationId}`. Don't apply again straight after a timeout. Registry manifests, by contrast, apply synchronously.

In steady state, the process manager runs `reconcileControlPlane()` before the managed microservices whenever the Controller workload is due. If the row says the Controller should run and its container is missing, Edgelet recreates it.

## From manifest to container

Edgelet builds a local launch spec from the manifest. This spec is separate from the microservice row that the Controller creates at registration.

| Manifest field or constant | Effect |
| --- | --- |
| `spec.controller.image` | Container image, stored on the deployment row |
| `spec.controller.registry` | Optional local registry ID for the pull. Default: registry ID `2` (`from_cache`). |
| `spec.controller.port` | Container API port. Default `51121`. Host port `51121` always maps to it. |
| `spec.console.port` | Container console port. Default `8008`. Host port `80` always maps to it. |
| Volumes | Named volumes `iofog-controller-db` (at `/home/runner/.npm-global/lib/node_modules/controller/src/data/sqlite_files/`) and `iofog-controller-log` (at `/var/log/iofog-controller`), stored under `{diskDirectory}/volumes/data/{controllerUuid}/`. Always private. |
| `spec.tls.path` | Read-only bind of a host directory to `/etc/iofog/controller-cert/` (`tls.crt`, `tls.key`, optional `ca.crt`) |
| `spec.tls.base64` | No bind. The certificates go in environment variables. |
| Capabilities | `NET_RAW` is always added. The container isn't privileged. |
| Network | Bridge network, not the host network |
| Labels | `edgelet.iofog.org/system=true`, `role=controller` and the workload identity labels, with scope `local` |
| Environment | `CONTROL_PLANE=Remote` always; see [Container environment](#container-environment) |

The process manager skips add, update and delete from the Controller for the microservice whose UUID is the ControlPlane's `controllerUuid`. That container's lifecycle belongs to the ControlPlane reconciler and its own commands: `controlplane restart`, a new `deploy -f`, and `controlplane delete`.

## Container environment

`BuildControllerEnv` sets the container's environment with these rules:

- Always set: `CONTROL_PLANE=Remote`, `CONTROLLER_UUID`, `CONTROLLER_NAMESPACE` and `CONTROLLER_NAME`.
- Every other variable is set only when its YAML field is present.
- Without `spec.controller.port` or `spec.console.port`, Edgelet sets neither `API_PORT` nor `CONSOLE_PORT`. The default ports `51121` and `8008` still apply through the port mappings.
- `CONSOLE_URL` is set only when `spec.console.url` isn't empty. Edgelet doesn't copy `spec.controller.publicUrl` into it.
- `spec.vault.basePath` is passed as written. Edgelet doesn't expand `$namespace`, so write the real path.

### Identity

| Source | Variable |
| --- | --- |
| Generated, stable UUID | `CONTROLLER_UUID` |
| `metadata.namespace` (default `default`) | `CONTROLLER_NAMESPACE` |
| `metadata.name` | `CONTROLLER_NAME` |
| Fixed value `Remote` | `CONTROL_PLANE` |

### spec.controller

| Field | Variable | When the field is missing |
| --- | --- | --- |
| `publicUrl` | `CONTROLLER_PUBLIC_URL` | Not set |
| `trustProxy` | `TRUST_PROXY` (`true` or `false`) | Not set |
| `port` | `API_PORT` | Not set. The port mapping still defaults to `51121`. |

### spec.console

| Field | Variable | When the field is missing |
| --- | --- | --- |
| `port` | `CONSOLE_PORT` | Not set. Host port `80` maps to `8008`. |
| `url` | `CONSOLE_URL` | Not set |

### spec.auth

| Field | Variable |
| --- | --- |
| `mode` | `AUTH_MODE` |
| `insecureAllowHttp` | `AUTH_INSECURE_ALLOW_HTTP` |
| `insecureAllowBootstrapLog` | `AUTH_INSECURE_ALLOW_BOOTSTRAP_LOG` |
| `bootstrap.username` | `OIDC_BOOTSTRAP_ADMIN_USERNAME` |
| `bootstrap.password` | `OIDC_BOOTSTRAP_ADMIN_PASSWORD` |
| `issuerUrl` | `OIDC_ISSUER_URL` |
| `issuerCa` | `OIDC_ISSUER_TLS_BASE64_CA` |
| `client.id` | `OIDC_CLIENT_ID` |
| `client.secret` | `OIDC_CLIENT_SECRET` |
| `consoleClient` | `OIDC_CONSOLE_CLIENT_ID` |
| `consoleClientEnabled` | `AUTH_CONSOLE_CLIENT_ENABLED` |
| `rateLimit.enabled` | `AUTH_RATE_LIMIT_ENABLED` |
| `rateLimit.maxRequestsPerWindow` | `AUTH_RATE_LIMIT_MAX_REQUESTS` |
| `rateLimit.windowMs` | `AUTH_RATE_LIMIT_WINDOW_MS` |
| `sessionStore.type` | `AUTH_SESSION_STORE_TYPE` |
| `sessionStore.ttlMs` | `AUTH_SESSION_STORE_TTL_MS` |
| `sessionStore.secret` | `AUTH_SESSION_SECRET` |
| `tokenTtl.accessTokenTtlSeconds` | `AUTH_ACCESS_TOKEN_TTL_SECONDS` |
| `tokenTtl.refreshTokenTtlSeconds` | `AUTH_REFRESH_TOKEN_TTL_SECONDS` |
| `oidcTtl.interactionTtlSeconds` | `AUTH_OIDC_INTERACTION_TTL_SECONDS` |
| `oidcTtl.grantTtlSeconds` | `AUTH_OIDC_GRANT_TTL_SECONDS` |
| `oidcTtl.sessionTtlSeconds` | `AUTH_OIDC_SESSION_TTL_SECONDS` |
| `oidcTtl.idTokenTtlSeconds` | `AUTH_OIDC_ID_TOKEN_TTL_SECONDS` |

### spec.database

| Field | Variable |
| --- | --- |
| `provider` | `DB_PROVIDER` |
| `user` | `DB_USERNAME` |
| `host` | `DB_HOST` |
| `port` | `DB_PORT` |
| `password` | `DB_PASSWORD` |
| `databaseName` | `DB_NAME` |
| `ssl` | `DB_USE_SSL` |
| `ca` | `DB_SSL_CA` |

### spec.events

| Field | Variable |
| --- | --- |
| `auditEnabled` | `EVENT_AUDIT_ENABLED` |
| `retentionDays` | `EVENT_RETENTION_DAYS` |
| `cleanupInterval` | `EVENT_CLEANUP_INTERVAL` |
| `captureIpAddress` | `EVENT_CAPTURE_IP_ADDRESS` |

### spec.systemMicroservices

Each key sets the image for one architecture slot:

| Key | Variable |
| --- | --- |
| `router.amd64` | `ROUTER_IMAGE_1` |
| `router.arm64` | `ROUTER_IMAGE_2` |
| `router.riscv64` | `ROUTER_IMAGE_3` |
| `router.arm` | `ROUTER_IMAGE_4` |
| `nats.amd64` | `NATS_IMAGE_1` |
| `nats.arm64` | `NATS_IMAGE_2` |
| `nats.riscv64` | `NATS_IMAGE_3` |
| `nats.arm` | `NATS_IMAGE_4` |

### spec.nats and spec.logLevel

| Field | Variable |
| --- | --- |
| `spec.nats.enabled` | `NATS_ENABLED` |
| `spec.logLevel` | `LOG_LEVEL` |

### spec.tls

With `spec.tls.path`, the directory must exist on the host and the path must be absolute. Edgelet mounts it read-only and sets:

| Condition | Variables |
| --- | --- |
| Always, in path mode | `SERVER_DEV_MODE=false`, `TLS_PATH_CERT=tls.crt`, `TLS_PATH_KEY=tls.key` |
| `ca.crt` is in the directory | Also `TLS_PATH_INTERMEDIATE_CERT=ca.crt` and `INTERMEDIATE_CERT=/etc/iofog/controller-cert/ca.crt` |

With `spec.tls.base64`:

| Field | Variable |
| --- | --- |
| The block is present | `SERVER_DEV_MODE=false` |
| `cert` | `TLS_BASE64_CERT` |
| `key` | `TLS_BASE64_KEY` |
| `ca` | `TLS_BASE64_INTERMEDIATE_CERT` |

### spec.vault

| Field | Variable |
| --- | --- |
| `enabled` | `VAULT_ENABLED` |
| `provider` | `VAULT_PROVIDER` |
| `basePath` | `VAULT_BASE_PATH` |
| `hashicorp.address` | `VAULT_HASHICORP_ADDRESS` |
| `hashicorp.token` | `VAULT_HASHICORP_TOKEN` |
| `hashicorp.mount` | `VAULT_HASHICORP_MOUNT` |
| `aws.region` | `VAULT_AWS_REGION` |
| `aws.accessKeyId` | `VAULT_AWS_ACCESS_KEY_ID` |
| `aws.accessKey` | `VAULT_AWS_ACCESS_KEY` |
| `azure.url` | `VAULT_AZURE_URL` |
| `azure.tenantId` | `VAULT_AZURE_TENANT_ID` |
| `azure.clientId` | `VAULT_AZURE_CLIENT_ID` |
| `azure.clientSecret` | `VAULT_AZURE_CLIENT_SECRET` |
| `google.projectId` | `VAULT_GOOGLE_PROJECT_ID` |
| `google.credentials` | `VAULT_GOOGLE_CREDENTIALS` |

### Secrets in output

`edgelet controlplane get --manifest` and `GET /v1/system/controlplane/manifest` return the YAML with secrets replaced by `***`. That covers the bootstrap password, the OIDC client secret, the issuer CA, the session store secret, the database password and CA, the TLS base64 values, and the vault tokens, keys and credentials. Other fields are shown as stored.

## Register the Controller microservice

After the node is provisioned, Edgelet registers the local Controller container with the Controller, so it appears in the node's microservice list with `isController: true`.

```mermaid
sequenceDiagram
  participant PM as Process manager
  participant FA as Field agent
  participant CP as Controller API

  PM->>PM: ControlPlane container running
  FA->>FA: provisioned + controllerUrl reachable
  loop Every 30s until success
    FA->>PM: container exists for controllerUuid
    FA->>CP: POST /api/v3/agent/controller/register
    CP-->>FA: 200 { uuid }
  end
  FA->>FA: persist controllerRegistered on deployment row
```

Registration needs all of these:

- The node is provisioned and connected to `controllerUrl`.
- A local ControlPlane row exists, with `desiredState` and `runtimeState` both `running`.
- A container exists for `controllerUuid`.
- The node is a system node (`isSystem: true`). Otherwise the Controller returns `403`.

Edgelet sends `POST /api/v3/agent/controller/register` with the node's credentials. The body contains:

| Field | Source |
| --- | --- |
| `uuid` | The ControlPlane's stable `controllerUuid` |
| `name` | Always `controller`, as the Controller's schema requires |
| `images` | `[{ containerImage, archId }]` from the manifest image and the host architecture |
| `registryId` | The manifest's registry, or `2` |
| `ports` | The same mappings as the container (`51121`, and `80` to the console port) |
| `volumeMappings` | The database and log volumes, plus the TLS bind when used |
| `env` | The same variables as the container |
| `capAdd` | Includes `NET_RAW` |

After a `200`, Edgelet sets `controllerRegistered` on the deployment row and the 30-second worker stops calling. Deprovisioning clears the flag.

When you apply a manifest again, Edgelet clears `controllerRegistered` and registers again, so the Controller updates the environment, image and ports. The new Controller is often not ready when the apply ends, so the worker repeats the request until it succeeds. Until then, Edgelet keeps the image and registry of the applied manifest and ignores those from the Controller. This also holds when the apply failed, or when the Controller refuses the request, for example because it does not have the registry. The Edgelet log then has the reason as `controller register request failed`.

When the Controller already has this microservice and answers `Port '…' is not available`, Edgelet logs a warning and registers without `ports`. The Controller then keeps the ports it has stored. Controller v3.9.6 and earlier always give this answer to a second registration. `edgelet controlplane restart` doesn't register again; it keeps the UUID, volumes and registration state.

The deployment has three names:

| Name | Value |
| --- | --- |
| Bridge DNS, `CONTROLLER_NAME`, `CONTROLLER_NAMESPACE` | `metadata.name` and `metadata.namespace` |
| Microservice name in the Controller's list and API | `controller` |
| Application of the system microservice in the Controller | `system-{nodeName}`, set by the Controller from the provisioned node, not from the YAML namespace |

`edgelet ms ls --source controlplane` shows the application and name from `metadata`. The Controller stores the registered row under its own rules above.

## Microservice list updates from the Controller

When `getChanges` includes `microserviceList`, the Controller client loads the microservices into SQLite. If a local ControlPlane exists, it then merges the Controller's row for `controllerUuid` as follows:

| Signal from the Controller | What Edgelet does |
| --- | --- |
| `delete: true` | Ignored while the ControlPlane exists. Edgelet logs a warning and clears the flag in memory. |
| `rebuild: true` | A rebuild that the Controller requests because of the registration itself is skipped once (`initialRebuildSkipped`), to avoid recreating the container right after it registered. Later rebuilds increment `generation`, mark the reconcile as needed and can pull on recreate. |
| Image or `registryId` differs from the local manifest, and `controllerRegistered` is set | Edgelet updates `spec.controller.image` or `spec.controller.registry` in the stored manifest, increments `generation` and recreates the container. |
| Any other field (environment, ports, configuration) | Not merged. Change the local YAML and run `edgelet deploy -f`. |

After the merge, the process manager reconciles the Controller from the manifest in SQLite. A change that arrives while Edgelet checks, restarts or replaces the container is applied in the next pass.

While the node is provisioned, `edgelet ms rm`, `stop`, `kill`, `start` and `restart` are rejected for the Controller's UUID. Use `edgelet controlplane restart` or deploy the YAML again. `controlplane delete` is rejected until you deprovision.

The Controller still polls status, logs and exec sessions for the registered Controller microservice like any other managed microservice. Only the container lifecycle is handled differently.

## Inspect the deployment

```bash
edgelet controlplane get
edgelet controlplane get --manifest   # secrets masked
edgelet ms ls --source controlplane
edgelet ms inspect <uuid|name|namespace.name>   # engine inspect (raw.engineInspect)
```

`controlplane get` shows the deployment status and manifest. `ms inspect` shows the engine's inspect of the running container, as for any microservice, not the manifest in SQLite.

## Restart the Controller

A restart stops and starts the Controller container. It keeps the deployment, the volumes and the UUID, and it works while the node is provisioned.

```bash
edgelet controlplane restart
edgelet controlplane restart --pull   # recreate and pull the image
edgelet controlplane get
```

To change the spec, image or environment, deploy the YAML again: `edgelet deploy -f controlplane.yaml`. `ms restart` on the Controller's UUID is rejected while the node is provisioned.

## Delete the deployment

```bash
edgelet controlplane delete
```

This is the only supported way to remove the Controller deployment and its private database and log volumes. It is rejected while the node is provisioned, so deprovision first. On an unprovisioned node, `edgelet ms rm` on the Controller's UUID is rejected too, and Edgelet recreates the container as long as the ControlPlane row exists. `edgelet deprovision --purge-volumes` doesn't remove these volumes.

The command removes every Controller container on the node, also ones that no deployment names any more. A deploy or restart of the Controller that is still running ends with an error.

## Ports

| Host | Container | Service |
| --- | --- | --- |
| `51121` | `spec.controller.port` (default `51121`) | Controller API |
| `80` | `spec.console.port` (default `8008`) | EdgeOps Console |

## DNS on the embedded engine

The Controller workload has the same identity scheme as other workloads: the application is `metadata.namespace` and the name is `metadata.name`. Workloads on the bridge network can reach the Controller by three names:

1. `edgelet.controller.svc.bridge.local`, a fixed alias.
2. `controller.<metadata.namespace>.svc.bridge.local`, a namespace alias.
3. `<metadata.namespace>.<metadata.name>.svc.bridge.local`, the standard `appName.microserviceName` form.

Set `controllerUrl` in the Edgelet configuration yourself. A deploy doesn't change it.

## Router CA

Site and local CA material (`siteCA`, `localCA`) isn't part of the ControlPlane manifest. Import it through the Controller's REST API after the Controller is up, for example with `potctl` or `iofogctl`.

## Watchdog

The watchdog doesn't remove the Controller container while its labels match the row: `edgelet.iofog.org/system=true`, `role=controller`, the UUID, the container ID and the image reference. A container started by hand with `docker run` and without that identity can be removed by the watchdog.

## Load a large image

`edgelet image load` loads an image archive asynchronously, like `edgelet image pull`:

```bash
edgelet image load /path/to/archive.tar
```

It polls for up to 30 minutes by default. Use `edgelet --timeout` to change that.

## Test fixtures

| Path | `metadata.namespace` | `metadata.name` | Use |
| --- | --- | --- | --- |
| `test/deployment-yamls/controlplane.yaml` | `bar` | `foo` | Development smoke test and manual apply |
| `test/control-plane/fixtures/controlplane-it.yaml` | `default` | `pot` | Integration tests. DNS names: `edgelet.controller…`, `controller.default…`, `default.pot…` |

Run the integration tests with `./test/control-plane/run-all.sh`. See the [control-plane test README](../../test/control-plane/README.md).
