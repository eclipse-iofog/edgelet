---
title: Troubleshoot Edgelet
description: "Find and fix common Edgelet problems: the daemon won't start, containerd fails, auth and CLI errors, volume locks and crash loops."
audience: operator
---

<!-- docs-lint-disable-file N1: Edgelet images are published to two registries; this page names both. -->

# Troubleshoot Edgelet

This page lists common problems on Edgelet nodes, how to recognise them and how to fix them. Each section starts with the symptom.

## Daemon won't start

Symptoms: `systemctl start edgelet` fails; no listening socket on `:54321`.

Checks:

1. Validate config paths and permissions:

   ```bash
   ls -la /etc/edgelet/
   edgelet system info
   ```

2. Review journal logs:

   ```bash
   sudo journalctl -u edgelet -n 100 --no-pager
   tail -f /var/log/edgelet/daemon-startup.log
   ```

3. Confirm `containerEngine` is valid on this platform:

   ```bash
   edgelet system version -o json | jq '{allowedEngines, containerEngine}'
   grep containerEngine /etc/edgelet/config.yaml
   ```

   Linux allows `edgelet`, `docker`, or `podman`. Darwin/windows allow `docker` or `podman` only.

4. Check disk space:

   ```bash
   df -h /var/lib/edgelet /var/lib/edgelet-containerd
   ```

   If usage grows after deleting microservices, private `VOLUME` data remains under `/var/lib/edgelet/volumes/data/` and shared names under `/var/lib/edgelet/volumes/shared/` until you reclaim with `edgelet volume`: see [Edgelet volumes](volumes.md). Scheduled prune and `edgelet system prune` do not delete those trees.

## Cgroup delegation (embedded edgelet engine)

Symptoms: daemon fails at startup with `controller cpu is not available`; `RunPodSandbox` errors; nested Docker deploy fails immediately.

Checks:

1. Confirm cgroup mode and driver:

   ```bash
   edgelet system status -o json | jq '{cgroupMode,cgroupDriver,cgroupNested,cgroupDelegatedControllers}'
   ```

2. On cgroup v2 hosts, verify delegated controllers in the edgelet cgroup:

   ```bash
   grep -E '^(cpu|memory|pids)' /sys/fs/cgroup/cgroup.controllers
   cat /sys/fs/cgroup/cgroup.subtree_control
   ```

3. Hybrid v1+v2: edgelet logs a warning and prefers unified v2. Migrate the host to pure cgroup v2 when possible. See [Edgelet cgroups](cgroups.md).

4. Nested edgelet container in Docker: `--privileged` is required:

   ```bash
   docker run -d --name edgelet --privileged \
     -v /var/lib/edgelet:/var/lib/edgelet \
     -v /etc/edgelet:/etc/edgelet \
     ghcr.io/eclipse-iofog/edgelet:<tag>
   ```

   The same image is also published as `ghcr.io/datasance/edgelet:<tag>`.

   Without `--privileged`, cpu/memory/pids controllers are not delegated and CRI cannot create sandboxes.

5. Non-systemd init (openrc, sysvinit, s6): edgelet uses the cgroupfs driver automatically. Ensure `/sys/fs/cgroup` is writable and controllers are mounted.

6. LXC/VM machine root (`/.lxc`, for example Alpine on OrbStack): the error says `LXC/VM machine root lacks delegated cgroup controllers`. The daemon enables the controllers at each start, but only those that the host gives to the machine. `cpu`, `memory` and `pids` must be in both lists:

   ```bash
   cat /sys/fs/cgroup/cgroup.controllers
   cat /sys/fs/cgroup/.lxc/cgroup.controllers
   ```

   If one is missing in the first list, enable it for this machine on the host, then restart the machine.

7. OpenRC, `cgroup mode could not be detected`: the cgroup filesystem is not mounted. The `edgelet` service starts OpenRC's `cgroups` service first. If the message stays, check that service:

   ```bash
   sudo rc-service cgroups start
   ls /sys/fs/cgroup
   ```

8. `RunPodSandbox` / `sd-bus call: Invalid unit name or type`: crun with `SystemdCgroup=true` (manual [`config.d` override](container-engine.md#customise-containerd) or an old edgelet build). Reinstall the current edgelet build: generated config must have `SystemdCgroup = false` for crun; systemd bare-metal hosts must stay in `edgelet.service` with no `cgroup.path`. Verify:

   ```bash
   edgelet system status -o json | jq '{cgroupDriver,cgroupContainerdPath}'
   grep -E '^\[cgroup\]|path =|SystemdCgroup' /var/lib/edgelet-containerd/config.toml
   cat /proc/$(systemctl show edgelet -p MainPID --value)/cgroup
   ```

9. `bpf pin to /sys/fs/bpf/crun/k8s_io/...`: often appears when `SystemdCgroup=true` was enabled for crun. Use a current edgelet build (`SystemdCgroup = false`). If BPF is still required on your host, ensure `/sys/fs/bpf` is mounted and `/sys/fs/bpf/crun/k8s_io` exists (see [Edgelet cgroups](cgroups.md)).

See [Edgelet cgroups](cgroups.md) for the full matrix.

## Microservices stop when Edgelet restarts

Symptoms: microservices stop or restart after `systemctl restart edgelet`, or during an upgrade.

Checks:

1. Look at the policy. `drain-all` stops microservices at every service stop; the default is `leave-running`:

   ```bash
   grep shutdownPolicy /etc/edgelet/config.yaml
   edgelet system status -o json | jq '."runtime.shutdownPolicy", ."runtime.agentPhase"'
   ```

2. Look for a second service. Earlier versions, such as v1.1.5, use one for the embedded engine, and stopping it stops the microservices:

   ```bash
   systemctl status edgelet edgelet-containerd --no-pager
   ```

   To move the node to one service, see [Nodes with a second service](workload-continuity.md#nodes-with-a-second-service).

3. Look at the versions. An upgrade from or to a version without `workload handover: yes` in `edgelet version --verbose` restarts each microservice once.

4. A change of `containerEngine` always creates microservices again.

WebAssembly microservices whose shim cannot be taken over restart once with Edgelet. See [Edgelet workload continuity](workload-continuity.md#after-a-crash).

## Embed bundle / data-plane restart

Symptoms: `edgelet` in a crash loop; journal shows `rename extracted bundle: file exists`; `Preparing data dir` on every start; microservices stuck after repeated restarts.

Diagnostic:

```bash
sudo journalctl -u edgelet -n 80 --no-pager
readlink /var/lib/edgelet/data/current/bin/aux/iptables   # expect xtables-legacy-multi
ls -la /var/lib/edgelet/data/current /var/lib/edgelet/data/.lock
```

Recovery ladder. On OpenRC, use `rc-service edgelet stop` and `rc-service edgelet start`:

1. Stop the service:

   ```bash
   sudo systemctl stop edgelet
   ```

2. In-place repair (aux symlink drift):

   ```bash
   sudo ln -sf xtables-legacy-multi /var/lib/edgelet/data/current/bin/aux/iptables
   ```

3. Start the service and wait for containerd:

   ```bash
   sudo systemctl start edgelet
   sudo journalctl -u edgelet -f   # Embedded containerd is ready
   ```

4. Last resort: extract the bundle again.

   ```bash
   sudo systemctl stop edgelet
   sudo rm -rf /var/lib/edgelet/data/<hash-dir> /var/lib/edgelet/data/<hash-dir>-tmp /var/lib/edgelet/data/.lock
   sudo systemctl start edgelet
   ```

   Replace `<hash-dir>` with the bundle directory name under `/var/lib/edgelet/data/` (not `current` or `previous` symlinks). After a healthy daemon start, only those two hash trees remain; leftover extracts from older upgrades are removed automatically.

## Upgrade stays on the old version

Symptoms: An upgrade finishes without changing the installed version. The journal or install output contains `exec data-plane drain: permission denied`. `findmnt /run` shows `noexec`. Releases that stage the drain runtime under `/run/edgelet/runtime-drain/` cannot execute it on that mount, so an upgrade that drains stops before the thin binary is replaced.

Checks:

```bash
findmnt /run
sudo tail -n 200 /var/log/edgelet/ota-install.log
ls -l /var/lib/edgelet/data/.runtime-drain/edgelet
/usr/local/bin/edgelet version --verbose
readlink /var/lib/edgelet/data/current
```

`/var/log/edgelet/ota-install.log` is the detached `install.sh` output from a controller upgrade. Each attempt truncates the file, then writes that attempt. A non-zero `install.sh` exit is also written to the edgelet service log.

Recovery: Install a release that stages the drain runtime under `diskDirectory` (`/var/lib/edgelet/data/.runtime-drain/` by default). `/run` can remain `noexec`. Then run the upgrade again. If the log says the drain did not verify, see [Leftover process holding a volume](#leftover-process-holding-a-volume).

## Catalog runtime / orphan shims after data-plane restart

Symptoms: `device or resource busy` on sandbox or task cleanup; `dial unix:///run/edgelet/containerd.sock: timeout`; journal mentions `left-over process` or `containerd-shim-*` after a stop of the service; catalog workloads (WASM, spin, etc.) fail to start until manual cleanup.

Checks:

```bash
sudo journalctl -u edgelet -n 80 --no-pager
pgrep -af 'containerd-shim-.*edgelet/containerd.sock' || true
pgrep -af -- '--edgelet-containerd-child' || true
```

Recovery:

1. Stop the service:

   ```bash
   sudo systemctl stop edgelet
   ```

   OpenRC: `rc-service edgelet stop`

2. Reap orphaned data-plane processes:

   ```bash
   sudo edgelet runtime reap-orphans --force
   ```

   Without `--force`, the command does nothing unless a drain was verified. With it, all microservices of the embedded engine are stopped too. It refuses while containerd runs.

3. Start the service:

   ```bash
   sudo systemctl start edgelet
   ```

The command only targets edgelet embedded containerd (`--edgelet-containerd-child` and shims referencing `/run/edgelet/containerd.sock`). It does not kill host Docker or Podman shims.

To upgrade catalog shims, see [Edgelet container engines](container-engine.md#restart-containerd-and-upgrade-shims).

## Containerd socket (edgelet engine)

Symptoms: `connection refused` to `/run/edgelet/containerd.sock`; microservices stuck in pull/create.

Checks:

1. Verify socket exists:

   ```bash
   ls -la /run/edgelet/containerd.sock
   ```

2. Check embedded containerd logs in daemon journal output.

3. Shim load errors such as `address: no such file` usually mean stale runtime task metadata. Edgelet clears it when it starts containerd, so restart the service:

   ```bash
   sudo systemctl restart edgelet
   ```

4. Look for orphan overlay mounts blocking cleanup:

   ```bash
   mount | grep edgelet
   ```

5. Restart daemon (graceful):

   ```bash
   sudo systemctl restart edgelet
   ```

## EdgeletAPI 401 / auth failures

Symptoms: CLI exits 3 (Unauthorized); `curl` returns 401.

Checks:

1. Token file present and readable:

   ```bash
   sudo ls -la /etc/edgelet/edgelet-api
   ```

2. CLI uses correct CA:

   ```bash
   edgelet auth whoami
   edgelet auth whoami -o json
   ```

3. Scripts must read the token file for each request. The token changes every few minutes and after a restart, a provision or a deprovision. Edgelet accepts only tokens that it signed itself.

4. Regenerate PKI only when directed: mismatched CA breaks existing CLI sessions.

## Controller status 401 / unexpected deprovision

Symptoms: Agent deprovisions during controller restart or OTA; logs show repeated `PUT status` 401 or 503; controller-host node loses controller SQLite.

Context (v1.0.2+): Edgelet no longer deprovisions on the first status 401. Auto-deprovision runs only after 5 consecutive status auth failures spanning at least 60 seconds, and is suppressed while OTA reprovision is pending or `Provision()` is in flight. Status 503 and `retryable: true` responses never deprovision.

Checks:

1. Controller version: full structured errors and readiness `/status` semantics require Controller ≥ v3.8.2. Older controllers still benefit from the streak gate but may return legacy error bodies.

2. During OTA or controller restart, expect transient 401 or 503 on status POST and ping; the agent should stay provisioned and retry.

3. If deprovision still occurs after sustained auth failures, verify the provision key was revoked (`delete-node` still deprovisions immediately) or Edge Guard hardware drift (see [Edge Guard hardware attestation](edgeguard.md)).

4. Inspect the Controller client logs for `status auth failure` deferral messages vs final deprovision after the gate opens.

## CLI connectivity (exit 10)

Symptoms: `Error[DAEMON_UNAVAILABLE]`; exit code 10.

Checks:

1. Daemon running:

   ```bash
   systemctl is-active edgelet
   edgelet system status
   ```

2. Socket override: if using `--socket`, path must match `/run/edgelet/edgelet.sock`.

3. Firewall: EdgeletAPI listens on port 54321 of all addresses of the node, with TLS. Remote access is not the default operator path, so close the port to other machines. Keep it open on the loopback interface for the CLI, and from the microservice networks for microservices that use the API.

## External Docker / Podman

Symptoms: `Cannot connect to Docker daemon`; containers not starting.

```bash
sudo systemctl status docker    # or podman.socket
ls -la /var/run/docker.sock
grep containerEngineUrl /etc/edgelet/config.yaml
```

Ensure the configured `containerEngineUrl` matches the running engine socket.

### New Docker containers fail with `unsupported protocol`

Symptoms: after a restart of containerd or a reboot, `docker run` ends with `failed to create TTRPC connection: unsupported protocol`, or with `connection refused` on containerd 1.7. Containers that were already running keep running.

Cause: Edgelet v1.1.5 and earlier link their own `containerd-shim-runc-v2` into `/usr/local/bin`, with every container engine. The containerd of Docker finds that link before its own shim. Containerd 2.2 and earlier cannot use it.

```bash
readlink /usr/local/bin/containerd-shim-runc-v2   # /var/lib/edgelet-containerd/bin/... on an affected host
```

Upgrade Edgelet. At its first start, the new version points the link to the shim that the packages of the host installed, for example `/usr/bin/containerd-shim-runc-v2`. Docker needs no restart. Start containers that failed during a boot again with `docker start`. On a host without another containerd, Edgelet removes the link.

If Docker or containerd was unpacked by hand into `/usr/local/bin`, the earlier Edgelet version replaced its shim. The link then stays and Edgelet logs a warning. After the upgrade, delete the link and install the shim of your containerd version again:

```bash
sudo rm /usr/local/bin/containerd-shim-runc-v2
sudo install -m 0755 <unpacked-archive>/containerd-shim-runc-v2 /usr/local/bin/
```

## Leftover process holding a volume

Symptoms: microservice status or `errorMessage` is `volume in use by a leftover process`; a new container logs `Cannot lock file` or another exclusive-lock error and exits (databases that exclusive-lock a file often do this). Common after an upgrade or a stop whose drain did not verify. The volume files are still on disk. A host process still has them open.

The processes of a microservice normally end with its container. When only the shim was killed, they run on, and Edgelet ends them before it creates the container again. The holder is usually something else on the host, for example a backup job or a `sqlite3` or `tail -f` session on a volume file. When both versions can hand microservices over, `install.sh --upgrade --drain` stops the microservices, but not such a process.

A container of another engine that mounts the volume directory can hold a file too. Edgelet usually can't detect it, because the process sees the file under another path. The microservice then starts without the wait text and can fail with the lock error.

Do not run `edgelet volume rm` (or delete `volumes/data/` / `volumes/shared/`) to clear the lock. That destroys retained data and does not stop the process that holds the file.

Checks:

1. Confirm the wait text:

   ```bash
   edgelet ms inspect <uuid|namespace.name> --summary
   ```

2. Read the journal and the upgrade log. `install.sh` prints `Microservices did not stop; nothing was changed` when the drain failed, and keeps the installed version.

   ```bash
   sudo journalctl -u edgelet -n 200 --no-pager | grep -i drain
   sudo tail -n 50 /var/log/edgelet/ota-install.log
   ```

3. Find the process that still has the volume open (default `diskDirectory` is `/var/lib/edgelet`):

   ```bash
   sudo lsof +D /var/lib/edgelet/volumes/data /var/lib/edgelet/volumes/shared
   sudo fuser -v /var/lib/edgelet/volumes/data /var/lib/edgelet/volumes/shared
   ```

Recovery: stop the process that holds the volume. Reconcile keeps the current runtime state and the text `volume in use by a leftover process` until that process is gone, including after an operator rebuild. The next cycle creates the container once the path is free.

On a node that is already up, stopping the holder is enough.

If an upgrade stopped with this error, stop the holder, then drain again while Edgelet runs. This command stops all microservices, and Edgelet starts them again afterwards. It also sends SIGKILL to every process that it finds with an open file under `volumes/data/` or `volumes/shared/`, including a backup. Stop such a process yourself first, so that it can end cleanly.

```bash
sudo edgelet runtime drain --direct
```

Exit 0 means that Edgelet finds no process with an open volume file any more. It doesn't cover containers of another engine. Then run the upgrade again.

## Microservice crash / restart loop

Symptoms: dashboard `errorMessage` empty during a crash; Docker/Podman exit looks silent; recreate hammers the node; `STUCK_IN_RESTART` after a container sat in `EXITING`. `Cannot lock file` on a persistent volume is a leftover process, not this crash loop: see [Leftover process holding a volume](#leftover-process-holding-a-volume). A running service whose new image will not download is not this crash loop: see [Image will not download](#image-will-not-download).

Checks:

1. Inspect the workload. Crash fields are the same on `GET /v1/ms/{id}` and `edgelet ms inspect`:

   ```bash
   edgelet ms inspect <uuid|namespace.name> --summary
   ```

   - `errorMessage` is the current failure. It stays set while the workload is failing, restarting, or has been RUNNING for less than 30 seconds after a crash. After 30 seconds of continuous RUNNING it is sent as `""`.
   - `lastError` / `lastErrorAt` is the last crash text (unix ms). It is not cleared on recovery. Operator rebuild resets `restartCount` to 0 and keeps `lastError`.
   - Docker/Podman text looks like `exitCode=N oomKilled=…` (plus `error=…` when the engine error is set). The embedded engine keeps `CRI reason=…`.

2. Crash loops delay recreate (10s, 20s, … up to 5 minutes). Status stays the real runtime state (`EXITING`, and so on): there is no extra “waiting” state. Operator rebuild, catalog becoming Ready, and a single non-restartable CRI recreate skip the delay. On the edgelet engine, containerd deletes the task after exit and status follows the CRI state. `CONTAINER_EXITED` is `exiting` and reconcile recreates it on this backoff. `CONTAINER_RUNNING` stays `running`. A container that has never started stays `created`.

3. `STUCK_IN_RESTART` means 10 real restarts in 10 minutes, not status-poll ticks. Use operator rebuild to retry.

4. Last crash text for controller-managed workloads is in-memory. Restarting `edgelet` may drop it until the next failure.

## No microservice starts after a power cut

Symptoms (embedded `edgelet` engine): after a power cut shortly after an image download, every microservice stops again right after its start. A restart or an upgrade of Edgelet doesn't help.

Cause: v1.1.5 and earlier record an image as ready before its files are written to disk. The power cut leaves empty files in the unpacked image. Later versions write the files first, but they don't repair images that are already damaged.

Check for damaged images. On a healthy node this lists a few files at most:

```bash
sudo find /var/lib/edgelet-containerd/root/io.containerd.snapshotter.v1.overlayfs/snapshots -type f -size 0 | head
```

To repair the node, remove the image store. This also removes files that containers wrote outside of their volumes. Volumes, configuration and the registration with the Controller stay.

1. Stop the microservices and Edgelet:

   ```bash
   sudo sh -c 'edgelet shutdown --drain; systemctl stop edgelet'
   ```

   On a node that still has the `edgelet-containerd` service, run `sudo systemctl stop edgelet edgelet-containerd` instead.

2. Make sure that nothing is mounted any more. This command must print nothing. Don't continue if it does:

   ```bash
   grep /var/lib/edgelet-containerd/ /proc/mounts
   ```

3. Remove the image store and start again:

   ```bash
   sudo rm -rf /var/lib/edgelet-containerd/root /var/lib/edgelet-containerd/state
   sudo systemctl start edgelet
   ```

Edgelet downloads the images again. Load images from a local archive again with `edgelet image load`.

## Image will not download

Symptoms: a service stays running after its image changes, or stays queued when nothing has started. `errorMessage` names a registry or pull error. Status is running or queued, not `FAILED`. This is not a crash loop.

Checks:

1. Inspect the workload. The field is on `GET /v1/ms/{id}` and `edgelet ms inspect`:

   ```bash
   edgelet ms inspect <uuid|namespace.name> --summary
   ```

   - If the workload is already running, it keeps running. Status stays running. `imagePullStatus` is `failed`, with the reason in `errorMessage`.
   - If nothing is running yet, status stays queued, with the same pull failure.
   - `imagePullStatus` is omitted while a pull is in progress and once the desired image is the one running.

2. Edgelet tries the download again, waiting longer each time (10s, 20s, … up to 5 minutes), until it works or the image is changed. Rebuild tries once immediately. Leaving rebuild on does not retry on every pass.

3. When the download works, the pull failure disappears and the workload is replaced.

4. A crash, a busy volume, or a container that fails to start is unchanged. See [Microservice crash / restart loop](#microservice-crash--restart-loop) and [Leftover process holding a volume](#leftover-process-holding-a-volume).

## Controller connectivity

Symptoms: `connectionToController` not ok in `edgelet system status`.

```bash
edgelet system status -o json | jq .connectionToController
curl -v "$(grep ^controller: /etc/edgelet/config.yaml | awk '{print $2}')/health"
edgelet config cert <base64-controller-cert>   # if TLS verification fails
```

## Embedded integration tests

For embedded-engine regressions on macOS, use the Lima VM pipeline:

```bash
./test/embedded/run-all.sh
```

See [../../test/embedded/README.md](../../test/embedded/README.md).

## Microservice exec

Symptoms: `Error[EXEC_START_TIMEOUT]`; attach fails with `Error[NOT_FOUND]`; controller exec works but local `ms exec` fails (or vice versa).

Checks:

1. Confirm the microservice container is running:

   ```bash
   edgelet ms inspect <uuid|namespace.name>
   edgelet ms ls
   ```

2. Retry after a start timeout: POST waits up to 15 seconds for the shell:

   ```bash
   edgelet ms exec <uuid> -- /bin/sh
   ```

   See [Edgelet exec sessions](exec-sessions.md) for the multi-session model and local vs controller limits.

3. Concurrent sessions: local CLI exec is unlimited per microservice; Controller exec is capped at 3 per microservice by the Controller. Multiple local sessions should not block each other after v1.0.0-rc.6.

4. Orphan containerd exec (embedded engine): if a prior exec crashed without cleanup, retry after the process manager orphan sweep or restart the microservice:

   ```bash
   edgelet ms restart <uuid>
   ```

5. Controller exec only: verify agent connectivity and that Controller v3.8.x (multi-exec sessions) is deployed. Status should list active controller session ids:

   ```bash
   edgelet system status -o json | jq '.connectionToController'
   ```

6. `execEnabled`: edgelet no longer gates exec on this flag. Session poll drives controller exec. Do not expect toggling `execEnabled` to fix attach issues.

## Collecting diagnostics

```bash
sudo journalctl -u edgelet --since "1 hour ago" > edgelet-journal.log
edgelet system status -o json > edgelet-status.json
edgelet system info -o json > edgelet-info.json
edgelet system version -o json > edgelet-version.json
```

Do not share `/etc/edgelet/edgelet-api` or private keys in support tickets.
