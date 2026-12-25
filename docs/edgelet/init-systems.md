---
title: Edgelet init systems
description: "Run Edgelet under systemd, OpenRC, procd and other Linux init systems: support tiers, unit ordering, cgroup delegation and the shared stop path."
audience: operator
---

# Edgelet init systems

This page covers how Edgelet integrates with Linux init systems: start order, cgroup delegation, engine dependencies and the shared stop path for the control service.

## Support tiers

| Tier | Init systems | SLA |
|------|--------------|-----|
| Tier 1 (production) | systemd, openrc (Alpine/Gentoo) | Full IT (`test/init/`) |
| Tier 2 (best effort) | sysvinit, busybox, s6, runit, procd (OpenWrt), upstart | Hardened templates; same preflight/shutdown helpers; documented limits |

## Distro × init × engine matrix

| Distro family | Typical init | Tier | `containerEngine=edgelet` | `docker` / `podman` |
|---------------|--------------|------|---------------------------|---------------------|
| Ubuntu / Debian / RHEL / Fedora | systemd | 1 | Recommended (DelegateSubgroup) | Drop-in orders after engine unit |
| Alpine / Gentoo | openrc | 1 | Allowed (cgroupfs; static embed required on musl) | `need docker` / `need podman` in `depend()` |
| OpenWrt | procd | 2 | Allowed (static embed; cgroupfs) | Operator wires docker/podman separately |
| RHEL legacy / old appliances | sysvinit | 2 | Allowed; cgroupfs driver | No engine unit ordering in LSB script |
| Buildroot / minimal images | busybox | 2 | Allowed; cgroupfs driver | No engine unit ordering |
| Container / minimal | s6, runit | 2 | Allowed | Operator wires engine separately |
| Ubuntu 14–16 era | upstart | 2 | Allowed | `pre-start` preflight only |

Production SLA: prefer systemd for embedded (`edgelet`) so cgroup v2 delegation uses `DelegateSubgroup`. Non-systemd embedded is supported (cgroupfs driver) but documented as best-effort for tier 2.

## Canonical packaging layout

| Item | Path |
|------|------|
| systemd unit | `packaging/init/systemd/edgelet.service` |
| Engine drop-ins | `packaging/init/systemd/edgelet.service.d/{docker,podman}.conf` |
| openrc / procd / sysv and busybox / s6 / runit / upstart | `packaging/init/{openrc,procd,sysvinit,s6,runit,upstart}/` |
| Shutdown helper | `scripts/edgelet-shutdown` → `/usr/libexec/edgelet/edgelet-shutdown` |
| Shipped templates on node | `/usr/share/edgelet/init/` |

Install uses `packaging/init/` only: there is no `packaging/systemd/` install path (CI-guarded).

## Shared helpers

| Helper | Command / path | When |
|--------|----------------|------|
| Preflight | `edgelet cgroup-preflight` | `start_pre` (openrc), sysv/s6/runit/upstart start, before daemon |
| Shutdown | `/usr/libexec/edgelet/edgelet-shutdown` → `edgelet shutdown` | the stop path of every init system. When the host goes down, it adds `--drain` |

Preflight on the thin `/usr/local/bin/edgelet` uses a procfs/cgroupfs-only probe (`DetectPreflight`); full cgroup subtree setup stays in the fat runtime (`Detect` / `Bootstrap` with `containerd/cgroups`).

`edgelet shutdown` asks the daemon to stop through EdgeletAPI, then falls back to SIGTERM and SIGKILL. What happens to microservices is described in [Edgelet workload continuity](workload-continuity.md).

One service, `edgelet`, runs the daemon on every init system. With the embedded engine, the daemon runs containerd too. Nodes that were installed with an earlier version can still have a second service; see [Nodes with a second service](workload-continuity.md#nodes-with-a-second-service).

`TimeoutStopSec=120` on systemd is `shutdownGracePeriodSeconds` (90) plus a 30 second buffer. A drain needs this time, for example at a host shutdown.

How `edgelet-shutdown` sees that the host goes down:

| Init system | Sign |
|-------------|------|
| systemd | `systemctl is-system-running` prints `stopping` |
| OpenRC | `RC_GOINGDOWN` or the `shutdown` runlevel |
| procd | the `shutdown` function of the service script |
| SysV, Upstart | runlevel 0 or 6 |
| BusyBox init | the shutdown script `rcK` stops the service |
| runit | `/etc/runit/stopit` is executable |
| s6 | none. A host shutdown doesn't drain. |

## systemd (Tier 1)

| Setting | Value |
|---------|--------|
| `Delegate` | `yes` |
| `DelegateSubgroup` | `supervisor` (avoids cgroup v2 EBUSY on restart) |
| `KillMode` | `process`. Microservices and their shims outlive the daemon |
| `ExecStop` | `/usr/libexec/edgelet/edgelet-shutdown` |
| Engine ordering | Install selects `edgelet.service.d/docker.conf` or `podman.conf`: not `sed` on the base unit |

```bash
systemctl cat edgelet
systemctl show edgelet -p DelegateSubgroup,TimeoutStopSec
```

When embedded containerd exits, the daemon starts it again after one second. After five exits within five minutes the daemon ends, and `Restart=always` starts it again. Microservices keep running.

The unit omits `ProtectSystem=strict` because the embedded engine needs `/etc/cni`, `/run`, `/var` and `/opt`. `install.sh` creates `/etc/cni/net.d`, `/run/edgelet` and `/run/containerd` before the first start.

## openrc (Tier 1)

- `depend()`: starts after `net`, so a restart of the network does not restart Edgelet, + optional `docker` / `podman` (install-time)
- `start_pre`: `edgelet cgroup-preflight`
- `stop`: `edgelet-shutdown`

```bash
rc-service edgelet restart   # microservices keep running
```

`supervise-daemon` starts the daemon again after a crash, without a limit (`respawn_max=0`, like `Restart=always` on systemd).

### Logging (openrc)

| Log | Source |
|-----|--------|
| `/var/log/edgelet/daemon.log` | OpenRC `output_log` / `error_log`: thin wrapper and pre-exec errors |
| `/var/log/edgelet/edgelet.0.log` (rotated) | Fat daemon after `edgelet daemon` starts (`logDirectory`) |

## procd (Tier 2: OpenWrt)

- Template: `packaging/init/procd/edgelet` (`USE_PROCD=1`)
- `start_service`: `edgelet cgroup-preflight` then `edgelet daemon` under procd respawn, without a limit on restarts
- `stop_service`: `/usr/libexec/edgelet/edgelet-shutdown`
- Storage: OpenWrt keeps `/var` in memory, so the database, images and volumes would be lost at each reboot. `install.sh` stops with an error on a new node until a disk is mounted at `/var/lib/edgelet`. Also mount one at `/var/lib/edgelet-containerd`

```bash
/etc/init.d/edgelet enable
/etc/init.d/edgelet start
/etc/init.d/edgelet stop
```

On some images the binary lives at `/usr/sbin/edgelet`; install.sh still defaults to `/usr/local/bin/edgelet`: adjust paths in the template if your image requires it.

Manual gate: [test/init/openwrt-procd-checklist.md](../../test/init/openwrt-procd-checklist.md).

## SysV init and BusyBox init (Tier 2)

Both use `packaging/init/sysvinit/edgelet.init`, a plain shell script. The init system does not start a service again that has ended, so the script runs a small loop that does.

| | SysV init | BusyBox init |
|---|---|---|
| Path | `/etc/init.d/edgelet` | `/etc/init.d/S99edgelet` |
| Start at boot | `update-rc.d`, `chkconfig`, or links in `/etc/rc*.d` | `rcS` runs `/etc/init.d/S*` |
| Log of the wrapper | `/var/log/edgelet/daemon.log` | the same |

## runit and s6 (Tier 2)

- runit: the service is in `/etc/runit/edgelet`, with a link in the directory that `runsvdir` serves.
- s6: the service is in the directory that `s6-svscan` serves, for example `/run/service/edgelet`. With `s6-linux-init` it is also in `/etc/s6-linux-init/current/run-image/service`, so it starts at boot. Without it, add the service to those that your system starts at boot; `install.sh` prints a warning.

## Portable embedded engine (static fat)

Fat `edgelet` in the embed tar is statically linked by default so musl hosts (Alpine, OpenWrt) can `exec` the runtime without glibc `ld-linux`. Build with `make build-linux-<arch>`; opt out via `STATIC_BUILD=false` for faster local builds only.

## Tier 2 limits

| Topic | Tier 2 behavior |
|-------|-----------------|
| `DelegateSubgroup` | Not available: no systemd delegation |
| Embedded cgroup driver | cgroupfs on non-systemd |
| Engine ordering | Manual / site-specific (except openrc tier 1) |
| Host shutdown on s6 | Microservices are not drained first |

All tier-2 templates call the same `edgelet-shutdown` helper as systemd.

## Install

```bash
sudo ./install.sh --bin-path=build/edgelet-linux-amd64 --container-engine=docker
```

Init detection: `scripts/lib/init-detect.sh`. It goes by the init system that runs, not by the installed tools, and ignores supervisors in containers. If none runs, for example in an image build, it goes by the installed tools. Unit install: `scripts/lib/init-edgelet.sh`. Stop and removal, shared with `uninstall.sh`: `scripts/lib/init-service.sh`.

`install.sh` ends with an error when Edgelet does not run 15 seconds after the service was started.

## Integration tests

See [test/init/README.md](../../test/init/README.md): systemd install smoke, Alpine openrc init/runtime, RHEL sysv checklist, OpenWrt procd checklist.

## Related docs

- [Edgelet cgroups](cgroups.md): cgroup driver detection for embedded engine
- [Edgelet workload continuity](workload-continuity.md): what a restart, upgrade or shutdown does to microservices
- [Install Edgelet](installation.md): install paths
- [Deploy Edgelet in production](deployment.md): production topology
