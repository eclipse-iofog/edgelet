---
title: EdgeletAPI v1 RBAC resources
description: The RBAC resource and verb that each EdgeletAPI v1 route needs, how HTTP methods map to verbs, and which tokens bypass the rules.
audience: developer
---

# EdgeletAPI v1 RBAC resources

Every EdgeletAPI v1 request is authorised against an RBAC resource and a verb. This page lists them per route, so you can write service account rules that grant exactly what a client needs. The mapping is in `internal/edgeletapi/rbac.go`.

Authorisation is deny by default. A route that isn't mapped is refused.

## How a request is authorised

The HTTP method sets the verb:

| Method | Verb |
| --- | --- |
| `GET` | `get` |
| `POST` | `create` |
| `PATCH`, `PUT` | `update` |
| `DELETE` | `delete` |

A few routes set their verb in code instead; the tables below mark them. In rules, `patch` and `put` are accepted as aliases of `update`, and `*` matches every verb.

All resources belong to the API group `edgelet.iofog.org/v1`. A rule under the group `*` also matches.

An EdgeletAPI admin token (`tokenUse` `edgeletapi` and a `sub` that starts with `system:edgeletadmin:`) passes every check. The CLI's local token is one. Any other token needs a rule in its `edgelet.iofog.org` claim, under `rbac.rulesByGroup`, that names the resource and verb. When a route has a resource name, such as a microservice ID, a rule with `resourceNames` must also list that name.

## System

| Route | Resource | Verb |
| --- | --- | --- |
| `GET /v1/system/status` | `system/status` | `get` |
| `GET /v1/system/info` | `system/info` | `get` |
| `GET /v1/system/version` | `system/version` | `get` |
| `POST /v1/system/provision` | `system/provision` | `create` |
| `DELETE /v1/system/provision` | `system/provision` | `delete` |
| `POST /v1/system/reload` | `system/reload` | `create` |
| `POST /v1/system/prune` | `system/prune` | `create` |
| `GET /v1/system/logs` | `system/logs` | `get` |
| `GET /v1/system/logs:stream` (WebSocket) | `system/logs/stream` | `get` |
| `GET /v1/system/gps` | `system/gps` | `get` |
| `POST /v1/system/gps` | `system/gps` | `create` |
| `GET /v1/system/config` | `system/config` | `get` |
| `PATCH /v1/system/config` | `system/config` | `update` |
| `POST /v1/system/controller/cert` | `system/controller/cert` | `update` (set in code) |
| `POST /v1/system/config/switch` | `system/config/switch` | `update` (set in code) |
| `GET /v1/system/controller` | `system/controller` | `get` |
| `GET /v1/system/controlplane` | `system/controlplane` | `get` |
| `DELETE /v1/system/controlplane` | `system/controlplane` | `delete` |
| `GET /v1/system/controlplane/manifest` | `system/controlplane` | `get` |
| `POST /v1/system/controlplane/restart` | `system/controlplane` | `create` (set in code) |
| `POST /v1/runtime/drain` | `runtime/drain` | `create` |

There is no top-level `edgelet prune` command. Use `edgelet system prune` or `edgelet image prune`.

## Images

| Route | Resource | Verb |
| --- | --- | --- |
| `GET /v1/images` | `images` | `get` |
| `POST /v1/images:pull` | `images/pull` | `create` |
| `GET /v1/images:pull/{operationId}` | `images/pull/status` | `get` |
| `POST /v1/images:load` | `images/load` | `create` |
| `GET /v1/images:load/{operationId}` | `images/load/status` | `get` |
| `POST /v1/images:prune` | `images/prune` | `create` |
| `POST /v1/images:remove` | `images/remove` | `create` |

## Models and Knowledge

| Route | Resource | Verb | Resource name |
| --- | --- | --- | --- |
| `GET /v1/models` | `models` | `get` | None |
| `GET /v1/models/{name}` | `models` | `get` | `{name}` |
| `DELETE /v1/models/{name}` | `models` | `delete` | `{name}` |
| `POST /v1/models:pull` | `models/pull` | `create` | None |
| `GET /v1/models:pull/{operationId}` | `models/pull/status` | `get` | None |
| `POST /v1/models:prune` | `models/prune` | `create` | None |
| `GET /v1/knowledge` | `knowledge` | `get` | None |
| `GET /v1/knowledge/{name}` | `knowledge` | `get` | `{name}` |
| `DELETE /v1/knowledge/{name}` | `knowledge` | `delete` | `{name}` |
| `POST /v1/knowledge:pull` | `knowledge/pull` | `create` | None |
| `GET /v1/knowledge:pull/{operationId}` | `knowledge/pull/status` | `get` | None |
| `POST /v1/knowledge:prune` | `knowledge/prune` | `create` | None |

## Volumes

| Route | Resource | Verb | Resource name |
| --- | --- | --- | --- |
| `GET /v1/volumes` | `volumes` | `get` | None |
| `GET /v1/volumes/shared/{name}` | `volumes` | `get` | `{name}` |
| `DELETE /v1/volumes/{uuid}` | `volumes` | `delete` | `{uuid}`. Private persistent `VOLUME` only. |
| `DELETE /v1/volumes/shared/{name}` | `volumes` | `delete` | `{name}`. Shared persistent `VOLUME` only. |
| `POST /v1/volumes:prune` | `volumes/prune` | `create` | None |

## Microservices

| Route | Resource | Verb | Resource name |
| --- | --- | --- | --- |
| `GET /v1/microservices/config` | `microservices/config/self` | `get` | None |
| `GET /v1/microservices/control` (WebSocket) | `microservices/control/self` | `get` | None |
| `GET /v1/ms` | `microservices` | `get` | None |
| `GET /v1/ms/{id}` | `microservices` | `get` | `{id}` |
| `DELETE /v1/ms/{id}` | `microservices` | `delete` | `{id}` |
| `POST /v1/ms/{id}/start` | `microservices` | `create` | `{id}` |
| `POST /v1/ms/{id}/stop` | `microservices` | `create` | `{id}` |
| `POST /v1/ms/{id}/restart` | `microservices` | `create` | `{id}` |
| `POST /v1/ms/{id}/kill` | `microservices` | `create` | `{id}` |
| `GET /v1/ms/{id}/logs` | `microservices` | `get` | `{id}` |
| `GET /v1/ms/{id}/logs:stream` (WebSocket) | `microservices` | `get` | `{id}` |
| `POST /v1/ms/{id}/exec/sessions` | `microservices` | `create` | `{id}` |
| `GET /v1/ms/{id}/exec/sessions/{sessionId}` | `microservices` | `get` | `{id}` |
| `DELETE /v1/ms/{id}/exec/sessions/{sessionId}` | `microservices` | `delete` | `{id}` |
| `GET /v1/ms/{id}/exec/sessions/{sessionId}:attach` (WebSocket) | `microservices` | `get` | `{id}` |

For `/v1/microservices/config` and `/v1/microservices/control`, the server takes the caller's microservice UUID from the JWT claim `iofog.org.microservice.uuid`. A microservice can only read its own configuration and control channel.

## Deploy

| Route | Resource | Verb | Resource name |
| --- | --- | --- | --- |
| `POST /v1/deploy/microservices:apply` | `deploy/microservices` | `create` | None |
| `GET /v1/deploy/microservices:apply/{operationId}` | `deploy/microservices/apply/status` | `get` | None |
| `POST /v1/deploy/microservices:validate` | `deploy/microservices` | `create` | None |
| `GET /v1/deploy/microservices` | `deploy/microservices` | `get` | None |
| `GET /v1/deploy/microservices/{id}` | `deploy/microservices` | `get` | `{id}` |
| `DELETE /v1/deploy/microservices/{id}` | `deploy/microservices` | `delete` | `{id}` |
| `POST /v1/deploy/registries:apply` | `deploy/registries` | `create` | None |
| `POST /v1/deploy/registries:validate` | `deploy/registries` | `create` | None |
| `GET /v1/deploy/registries` | `deploy/registries` | `get` | None |
| `GET /v1/deploy/registries/{id}` | `deploy/registries` | `get` | `{id}` |
| `DELETE /v1/deploy/registries/{id}` | `deploy/registries` | `delete` | `{id}` |
| `POST /v1/deploy/models:apply` | `deploy/models` | `create` | None |
| `POST /v1/deploy/models:validate` | `deploy/models` | `create` | None |
| `POST /v1/deploy/knowledge:apply` | `deploy/knowledge` | `create` | None |
| `POST /v1/deploy/knowledge:validate` | `deploy/knowledge` | `create` | None |
| `POST /v1/deploy/runtimeclasses:apply` | `deploy/runtimeclasses` | `create` | None |
| `GET /v1/deploy/runtimeclasses:apply/{operationId}` | `deploy/runtimeclasses` | `get` | None |
| `POST /v1/deploy/runtimeclasses:validate` | `deploy/runtimeclasses` | `create` | None |
| `GET /v1/deploy/runtimeclasses` | `deploy/runtimeclasses` | `get` | None |
| `GET /v1/deploy/runtimeclasses/{name}` | `deploy/runtimeclasses` | `get` | `{name}` |
| `DELETE /v1/deploy/runtimeclasses/{name}` | `deploy/runtimeclasses` | `delete` | `{name}` |
| `GET /v1/deploy/runtimeclasses:delete/{operationId}` | `deploy/runtimeclasses` | `get` | None |
| `POST /v1/deploy/controlplane:apply` | `deploy/controlplane` | `create` | None |
| `GET /v1/deploy/controlplane:apply/{operationId}` | `deploy/controlplane/apply/status` | `get` | None |
| `POST /v1/deploy/controlplane:validate` | `deploy/controlplane` | `create` | None |

<!-- TODO(verify): the previous page listed deploy/runtimeclasses/apply/status and deploy/runtimeclasses/delete/status for the two RuntimeClass operation routes. rbac.go maps both to deploy/runtimeclasses, because the "/v1/deploy/runtimeclasses" prefix case catches them. Confirm which is intended. -->

## Auth

| Route | Resource | Verb |
| --- | --- | --- |
| `GET /v1/auth/whoami` | `auth/whoami` | `get` |
| `GET /v1/auth/tokens` | `auth/tokens` | `get` |
| `POST /v1/auth/tokens/revoke` | `auth/tokens` | `create` |

## Related pages

- [EdgeletAPI v1 guide](edgelet-api-v1.md): transport, tokens and errors
- [EdgeletAPI v1 OpenAPI specification](edgelet-api-v1-openapi.yaml)
- [Service account module](modules/serviceaccount.md): how microservice tokens get their rules
