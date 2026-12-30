---
title: Edgelet exec sessions
description: Open interactive exec sessions into microservice containers from the Edgelet CLI or through the Controller, and how sessions are tracked.
audience: operator
---

# Edgelet exec sessions

You can open several interactive exec sessions into a microservice container at the same time, either through the Controller or with `edgelet ms exec` on the node. Each session has its own ID, WebSocket attach path and exec process. The model matches the Controller's multi-session exec in v3.8 and later.

## Overview

| Concern | Controller-initiated exec | Local `edgelet ms exec` |
|---------|---------------------------|-------------------------|
| Who opens the session | A user, through the Controller or the EdgeOps Console | Operator CLI on the node |
| Session discovery | Field agent polls `GET /api/v3/agent/exec/sessions` | `POST /v1/ms/{id}/exec/sessions` |
| Attach transport | Agent WebSocket `…/exec/microservice/{uuid}/{sessionId}` | `GET /v1/ms/{id}/exec/sessions/{sessionId}:attach` |
| Concurrent limit | 3 per microservice (Controller quota) | Unlimited (node resources only) |
| Reported in status | Yes: `execSessionIds[]` on agent status | No: local sessions aren't reported to the Controller |

Exec sessions are modeled like log sessions: poll a session list, attach per `sessionId`, reconcile when rows disappear.

See also: [EdgeletAPI v1 guide](edgelet-api-v1.md) (local API routes), [Controller client module](modules/fieldagent.md) (controller bridge), [Process manager module](modules/processmanager.md) (runtime registry).

## Local exec (`edgelet ms exec`)

```bash
edgelet ms exec <uuid|namespace.name>
edgelet ms exec <uuid> -- /bin/sh -c 'ps aux'
```

Flow:

1. CLI calls `POST /v1/ms/{id}/exec/sessions` with the remote command (default interactive shell).
2. EdgeletAPI waits up to 15 seconds for the shell to start before returning.
3. CLI attaches over WebSocket and streams stdin/stdout/stderr until the remote command exits.

Multiple local sessions on the same microservice can run concurrently. Each session gets a unique runtime exec id (`{containerID[:12]}-local-{uuid[:8]}`) so local CLI exec does not collide with controller sessions.

### Scripts and pipes

When stdin of `edgelet ms exec` is not a terminal, as in a script, a cron job or a pipe, the command gets no terminal either:

```bash
version=$(edgelet ms exec <uuid> -- cat /etc/alpine-release)
edgelet ms exec <uuid> -- sh -c 'cat > /data/import.sql' < import.sql
```

- `edgelet ms exec` waits for the command, also when stdin is empty or closed, and ends with the exit code of the command.
- stdout and stderr of the command stay separate, and lines end with `\n`.
- The command sees the end of its input when stdin ends.
- When the command can't start, or the connection to Edgelet ends first, `edgelet ms exec` ends with an error and a code other than 0.

With a terminal on stdin, the command gets a terminal, and its stderr arrives on stdout.

An attached session runs for up to 10 minutes. Then Edgelet stops it, and `edgelet ms exec` ends with an error. When the client leaves and the command still writes output, Edgelet stops the session at once. With the embedded engine, this also ends the command, but not processes that the command started itself. With Docker and Podman, only the session ends, and the command can keep running.

The output is sent as text. Bytes that are not valid UTF-8, as in a binary file, are replaced. Encode such data, for example with `base64`.

A process that the command leaves in the container, such as `sh -c 'server &'`, does not hold the session open. The session ends when there is no output for 2 seconds after the end of the command, and after about 10 seconds when the process keeps writing.

### Attach messages

Over the WebSocket, binary messages from the client are input for the command. These JSON text messages control the session:

| Message | Effect |
| --- | --- |
| `{"type": "resize", "cols": 120, "rows": 40}` | Sets the size of the terminal |
| `{"type": "closeStdin"}` | Ends the input of a command without a terminal |

Edgelet sends output as `{"stream": "stdout", "line": "..."}` or with `"stream": "stderr"`. The last message has `"stream": "control"` and the `exitCode`. When the command could not start or was stopped by Edgelet, it also has `error`, and `exitCode` is 1.

A session has a terminal unless the create request has `"tty": false`.

### Start timeout

If the shell does not become ready within 15 seconds, the API returns HTTP 504 with code `EXEC_START_TIMEOUT`. The CLI surfaces:

```text
Error[EXEC_START_TIMEOUT]: Interactive shell did not start within 15 seconds. Retry `edgelet ms exec`; if the problem persists, check microservice and engine logs.
```

Common causes: engine overload, or stale containerd exec state after a prior crash.

A shell that can't start, for example because the image has no `/bin/sh`, does not wait for the timeout. With the embedded engine, the API returns HTTP 500 with the cause. Docker and Podman report the cause as output of the session.

## Controller-initiated exec

When a user opens an exec session through the Controller:

1. Controller creates a session row and sets `execSessions: true` on the next `config/changes`.
2. The Controller client in Edgelet polls the session list and opens one agent WebSocket per pending row.
3. MessagePack relay frames use `execId` = `sessionId` (not containerd runtime ids).
4. When the session row disappears from the poll, the agent tears down that attachment only.

The legacy single-session path (`WS /agent/exec/{microserviceUuid}` with init MessagePack pairing) is removed in v1.0.0-rc.6.

### Status reporting

Agent status includes controller attachment session ids per microservice:

```json
"execSessionIds": ["session-uuid-1", "session-uuid-2"]
```

Values are controller session ids for attachments this agent holds: not containerd exec process names and not local CLI sessions.

## `execEnabled` (deprecated)

Edgelet no longer uses the microservice `execEnabled` flag to open or keep exec sessions. Controller multi-exec session poll (`execSessions: true`) drives attach and teardown.

The SQLite column may still exist on upgraded databases; removal from the microservice model is an application-level cleanup with no schema migration in this release. Operators do not need to toggle `execEnabled` for exec to work.

## Related operations

- Control plane restart stops interactive exec on the controller microservice before bounce: see [Run a Controller on an Edgelet node](control-plane.md#restart-the-controller).
- Health checks use a separate short-lived exec path (`ExecWithExitCode`) and are not part of the interactive session registry.

## Troubleshooting

See [Troubleshoot Edgelet](troubleshooting.md#microservice-exec) for timeout, orphan session, and concurrent-session scenarios.
