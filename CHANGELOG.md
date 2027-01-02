# Changelog

All notable changes to Edgelet are documented in this file. The changes of edgelet-kube are in [kube/CHANGELOG.md](kube/CHANGELOG.md).

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [v1.2.0]

### Added

- **Signed images with SBOM and provenance:** the edgelet and debugger images get a BuildKit SBOM and SLSA provenance attestation and a keyless cosign signature. Verify with `cosign verify <image>@<digest> --certificate-identity-regexp '^https://github.com/<owner>/edgelet/' --certificate-oidc-issuer https://token.actions.githubusercontent.com`.
- **SELinux:** `selinux: "on"` in `config.yaml` gives every microservice of the embedded engine an SELinux label of its own. It is off by default. `edgelet selinux install` loads the policy module it needs, on top of the package `container-selinux`, and labels the files of Edgelet. `tmpfs` mounts and a `/dev/shm` with a set size get a label that the microservice can write to. Bind mounts need a label that the operator sets.
- **Container security at start:** Edgelet logs whether seccomp, AppArmor, and SELinux protect microservices, and warns when something is missing. On a host with AppArmor but without `apparmor_parser`, microservices ran without a profile and no log line said so.
- **Upgrade without stopping microservices:** when the installed and the new version can both hand microservices over, `install.sh` replaces the embedded runtime while they keep running. The same applies to a rollback. `edgelet version --verbose` shows this as `workload handover: yes`. An upgrade from an earlier version still drains the node first.
- **Clean stop on request:** `edgelet shutdown --drain` stops microservices before the daemon stops, whatever `shutdownPolicy` says. Stop the service right after it, or the init system starts the daemon again. It applies to the embedded engine on a one-service install.
- **Forced reap:** `edgelet runtime reap-orphans --force` stops containers and shims left without containerd when no drain was verified. It refuses while Edgelet runs containerd.
- **SBOM and licenses:** the SBOM and `LICENSE-3RD-PARTY.md` now include the C libraries that are linked statically into crun and the Linux runtime, such as glibc, libseccomp and libsystemd. The SBOM of a release binary names their package and version.
- **SPDX files:** `sbom.spdx.json` and the SPDX files of a release follow SPDX 2.3 in two places. Checksums use the algorithm name `SHA256`, not `SHA-256`, and the texts of licenses outside the SPDX list are under `hasExtractedLicensingInfos`. Before, strict SPDX tools rejected the files. `licensegen` uses license-gen v1.0.2, which has both corrections.

### Fixed

- **Signals between processes on new Ubuntu 26.04 kernels:** processes in a container can signal each other again. Before, AppArmor on the host refused it, for example with `kill: Permission denied`. The official PostgreSQL image did not start, and other programs could hang. The default AppArmor profile now allows these signals. `dig` and `nslookup` of BIND 9.18 still crash in a container there, because Ubuntu has AppArmor profiles of its own for them. Microservices of the embedded engine also get an error now when they open an `AF_ALG` or `AF_VSOCK` socket. containerd is now v2.3.8-k3s1. **After an upgrade on a host with AppArmor, restart the host once:** the old profile stays loaded until then.
- **Values without quotes in `config.yaml`:** numbers, `true` and `false` are now read without quotes too, for example `diskLimit: 50` or `secureMode: true`. Before, Edgelet ignored such a value without a message, used the default, and wrote an empty value at the next save. **Check `config.yaml` before an upgrade:** a value that was ignored so far takes effect, for example `secureMode`, `edgeGuardFrequency`, `watchdogEnabled` or a limit. A value outside the allowed range now stops the start with an error that names the setting. A value that was already saved as empty has to be set again.
- **Turning `devMode` off:** `edgelet config --dev-mode false` and a quoted `"false"` for `devMode` or `watchdogEnabled` in `config.yaml` now turn the setting off. Before, they turned it on.
- **Controller upgrade on a node:** after a deploy of a control plane with another Controller image, the new image stays. Before, on a provisioned node, Edgelet told the Controller about the new image only once, while the new Controller was still starting. The request failed, and within seconds Edgelet took the old image back from the Controller, although the deploy reported success. Edgelet now repeats the request until it succeeds and keeps the deployed image until then. This also works with Controller v3.9.6 and earlier. A node where the old Controller came back is repaired by the next deploy. Upgrade Edgelet before the Controller. An image that is changed on the Controller still reaches the node.
- **Controller changes from the Controller:** when the image or the registry of the controller microservice is changed on the Controller, or its rebuild is requested there, the node now applies it. Before, Edgelet could overwrite the change with an older copy of its own record while it checked the container. The old container then kept running without an error. The same happened when the container could not be replaced at the first attempt, for example because the engine did not answer. Edgelet now shows that error and tries again. A status update of the container also no longer overwrites a deploy, and a change from the Controller that arrives during a deploy no longer undoes it.
- **Controller restart:** `edgelet controlplane restart` and a new `edgelet deploy` of a control plane replace the Controller container once. Before, Edgelet could start a second one in the background at the same time. The Controller was then created several times, and the command could end with an error.
- **Microservice restart:** only one replacement of the container of a microservice runs at a time. Before, `edgelet ms restart` stopped the container, and Edgelet saw the stop and started a replacement of its own at the same time. One of them then removed what the other had just created: the command could end with `can't find shim for sandbox`, the microservice could start twice, and an unused shim could stay behind. A restart, a start or a deploy now waits while Edgelet replaces the container, for example during an image pull. A restart that waited, and then finds the microservice running in a new container, does not restart it again. After one minute of waiting the command ends with a timeout, and the restart continues in the background.
- **Rebuild requests from the Controller:** a rebuild that the Controller requests is now done when another list of microservices arrives first. Before, Edgelet lost the request when such a list came before the rebuild had started, for example while an earlier rebuild of the same microservice was still pulling its image. The container then kept its old configuration without an error. A request that waits, for example for a volume or after a failed pull, now also stays until it is done, and a restart of Edgelet keeps it.
- **`edgelet ms exec` in scripts:** without a terminal on stdin, as in a script, a cron job or a pipe, `edgelet ms exec` now waits for the command, prints all its output and ends with its exit code. Before, it ended as soon as stdin ended: the output was often missing, and the exit code was 0 also for a failed command. The command now also runs without a terminal in this case: stderr stays separate from stdout, lines end with a line feed only, and the command sees the end of its input. In the API, `"tty": false` in a request for an exec session now has this effect; without it, the command gets a terminal as before. **Check scripts that use `edgelet ms exec`:** a failed command now makes them fail, and they wait until a long command ends.
- **Last output of `edgelet ms exec`:** the last lines of a command are no longer lost, also with a terminal and in exec sessions from the Controller. A command that cannot start, whose session reaches the limit of 10 minutes, or whose connection ends early now gives an error. Before, the exit code was 0. When the client leaves while the command writes output, Edgelet ends the session.
- **Short exec sessions:** when a session ends or fails within a fraction of a second, Edgelet notices it at once. Before, it waited 15 seconds for the session to start. In this time, a session from the Controller held up the next session and other changes from the Controller for that node. In a container without `/bin/sh`, a session from the Controller now closes at once, and `edgelet ms exec` without a command shows the cause at once instead of `EXEC_START_TIMEOUT`. When the connection to the Controller is lost as a session ends, the session now closes after the reconnect.
- **Connections to a new microservice:** a microservice can get the address of one that is gone. The host and the other microservices on the bridge network can now connect to it at once. Before, their connections could hang for up to about 12 seconds after its start.
- **Host network microservices from `edgelet deploy`:** a microservice with `hostNetworkMode: true` keeps running. Before, Edgelet took it for a microservice that was deleted on the Controller, and removed and created its container again and again, in v1.1.5 about once a minute. `edgelet deprovision --scope local` now also keeps such a microservice running. The scope of these containers, in the label `edgelet.iofog.org/scope` and in `EDGELET_SCOPE`, is now `local` instead of `managed`. After an upgrade, Edgelet replaces an existing container one last time.
- **DNS names of microservices from `edgelet deploy`:** on a node that also has microservices from the Controller on the bridge network, names such as `edgelet.<name>` keep resolving. Before, they were gone within a minute after the start of the microservice.
- **Controller delete:** after `edgelet controlplane delete`, the Controller stays away. Before, Edgelet could start it again within seconds while the command reported success, and the new container had an empty database. A delete also ends a deploy, a restart or an image pull of the Controller that is still running, and that deploy or restart ends with an error. The command now removes every Controller container on the node, also older ones that an earlier version left running after a delete, and their database and log volumes. It does so also when `edgelet controlplane get` finds no control plane any more.
- **Commands that name a shim:** when Edgelet cleans up shims, it ends only processes that are a shim of its own containerd. Before, it also ended any command that had the name of a shim and the containerd socket in its arguments. An installation over SSH with a WebAssembly shim could stop with status 143 for this reason.
- **Removing a microservice:** `edgelet ms rm` also removes the container of a microservice from `edgelet deploy` when Edgelet has replaced that container, for example after a restart of the service. Before, the new container could keep running after the command, seen with WebAssembly microservices.
- **Removing a microservice while its container is replaced:** `edgelet ms rm` of a microservice from `edgelet deploy` also works while Edgelet replaces the container or a deploy is still running. A deploy that is still running ends with an error. Before, the new container could keep running after the command reported success.
- **Names in `edgelet ms`:** `rm`, `start`, `stop`, `restart`, `kill`, `inspect`, `logs` and `exec` accept the name of a microservice alone, besides the UUID, `application.name` and the start of the container ID. Before, `edgelet ms rm <name>` reported success and removed nothing, and the other commands ended with `microservice not found`. A name that more than one microservice has is refused, and the message lists their UUIDs.
- **Removing a microservice that does not exist:** `edgelet ms rm` and `DELETE /v1/ms/{id}` end with an error (404) when no microservice matches. Before, they reported success, also for a mistyped name and for a microservice that was already removed. A container ID needs at least its first 12 characters here, so that a short name cannot remove another microservice.
- **Failed removal:** `edgelet ms rm` ends with an error when the container of a microservice from `edgelet deploy` cannot be removed. The microservice stays in `edgelet ms ls` as deleting, and Edgelet tries again. Until it is gone, `start`, `stop` and `restart` of it end with an error. Before, the command reported success and the container kept running.
- **Secrets and config maps after a failed request:** when Edgelet cannot get the changed secrets and config maps from the Controller, for example after a timeout, it tries again at the next poll. Before, it told the Controller that the change was done, and the node kept the old content until the next change.
- **Changes at the start of Edgelet:** a change that the Controller reports at the first poll after a start is now always loaded. Before, Edgelet could skip it when it had connected again within the last two minutes, and told the Controller that the change was done. This concerned registries, secrets and config maps, models, Knowledge, runtime classes and microservices.
- **Init systems other than systemd and OpenRC:** Edgelet now starts on s6, on BusyBox init and on OpenWrt, where the installation failed or ended without a running service. On SysV init, Edgelet starts again after a crash. On runit, an uninstall also completes when the stop takes longer than 7 seconds. On OpenWrt there is no limit on restarts after crashes any more, and `install.sh` stops when `/var/lib/edgelet` is in memory. The installer now detects the init system that runs, not one that is only installed, and it ends with an error when Edgelet does not run after the installation. OpenWrt (procd) moves from tier 1 to tier 2.
- **Cgroups on OpenRC:** the `edgelet` service now starts OpenRC's `cgroups` service first. On Alpine, where nothing else starts it, Edgelet ended with `cgroup mode could not be detected`. The boot service `edgelet-cgroup-prep` is gone, and `install.sh` removes it. Edgelet prepares the cgroups of LXC and OrbStack machines itself at each start.
- **Uninstall of v1.1.5 after a containerd crash:** `uninstall.sh` now also stops microservices that containerd no longer knows. Before, it ended with `unknown flag: --force` and asked for a reboot. It stops only processes of Edgelet's own containers, and none while containerd still runs.
- **Network restart on OpenRC:** a restart of the network service no longer restarts Edgelet.
- **Uninstall:** `uninstall.sh` also removes the network of the microservices, the bridge `edgelet0` and the shell completion file. Before, network namespaces and interfaces stayed until the next reboot. Microservices that kept running after a stop of the service are stopped too. Before, they went on after the uninstall, and `--remove-data` deleted their data. All services that an earlier installer left are stopped and removed, not only the first one found. When Edgelet or a microservice cannot be stopped, or something below the data directories stays mounted, `--remove-data` now deletes no data and ends with an error. It also deletes the data when `/var/lib/edgelet` is a symbolic link, and removes the links in `/usr/local/bin` that point to deleted files. A disk mounted at `/var/lib/edgelet` or `/var/lib/edgelet-containerd` is emptied and stays mounted. Mounts of edgelet-kube on the same host are not touched. On Docker and Podman nodes, the microservices and the network `edgelet` are removed too. Before, the containers kept running, and `--remove-data` deleted their data. Containers that Edgelet did not create stay, and so do those of an engine on another socket than the default one.
- **Download check:** `install.sh` checks a downloaded binary against the `SHA256SUMS` of its release. Before, it checked only when a checksum was given, and `--checksum-path` accepted any file whose name was in the list. A rollback that has to download the previous version checks it against the checksum recorded at its installation. Without `--version`, it now accepts only a release of Edgelet, not of another product in the same repository.
- **Microservices after a containerd restart:** with `containerEngine: edgelet`, microservices keep running when embedded containerd or Edgelet is killed, crashes and starts again, and each one runs once. Before, the old containers kept running, Edgelet started new ones next to them, and both could write to the same volume. `edgelet ms ls` showed only the new ones. The same applies to a one-service install with `shutdownPolicy: leave-running`, where a normal restart had this effect. Containers that the new containerd cannot take over are stopped first and start once: WebAssembly containers whose shim cannot be taken over, and containers that an earlier version left running, which includes the upgrade. The latter get SIGTERM, up to 10 seconds, then SIGKILL. The stop signal set in the image is not used in this case.
- **Microservices whose shim was killed:** when the shim of a microservice ends, for example because the out-of-memory killer ended it, Edgelet notices it at once, ends the processes of the old container, and starts the microservice again: one from the Controller after the usual restart delay, one from `edgelet deploy` at once. Before, it took up to a minute, and the old processes kept running next to the new container without an entry in `edgelet ms ls`. Both could write to the same volume. `edgelet ms stop` and `edgelet ms rm` also end such processes. They get SIGTERM, up to 10 seconds, then SIGKILL. There are two exceptions. If Edgelet or containerd has restarted since the microservice started, for example in an upgrade, containerd ends the processes with SIGKILL at once. A process that writes output after its shim has ended can end by itself before it gets SIGTERM. When a process cannot be ended, Edgelet does not start a second container and tries again.
- **Embedded containerd restart:** when containerd exits, Edgelet starts it again after one second, without a restart of the data-plane service or the daemon. Containerd that gives no answer for two minutes is killed and started again. After five exits within five minutes the process ends, so that the init system can start it again.
- **Start of both services:** `edgelet` and `edgelet-containerd` no longer prepare the embedded runtime files at the same time; one waits for the other. Before, one of them could exit with `prepare embedded runtime: ... file exists` or `no such file or directory` when they started together, mostly after an upgrade or on a busy node. The init system then started it again.
- **Power cut after an image download:** with `containerEngine: edgelet`, the files of an unpacked image are written to disk before the image counts as ready. Before, a power cut within about 30 seconds of a download or an image load could leave these files empty, also those of the sandbox image. No microservice then started again, and a restart or an upgrade did not repair it. A pull can take longer on slow storage. This change does not repair a node that is already in this state; see "No microservice starts after a power cut" in `docs/edgelet/troubleshooting.md`.
- **Runtime state after a reboot:** Edgelet clears the runtime state of containers that ran before the reboot when it starts containerd.
- **Uninstall:** `uninstall.sh` disables `edgelet.service` also when `edgelet-containerd.service` is not installed, and removes the `edgelet-cgroup-prep` service on OpenRC. On a one-service install it also stops microservices when `shutdownPolicy` is `leave-running`. On OpenRC it waits until the microservices have stopped, for up to 120 seconds, and then removes the files. Before, it returned while they were still stopping when the service file of v1.1.5 was still installed, as after an upgrade with the older script. `EDGELET_CONTAINERD_STOP_SEC` changes the limit.
- **Stop during an image pull:** a stop of Edgelet ends a running image pull instead of waiting for it. With `containerEngine: edgelet`, Edgelet also no longer starts microservices again while `edgelet-containerd` stops them. Before, such a start could pull an image from a containerd that had already stopped. The stop of `edgelet` then took until `shutdownGracePeriodSeconds`, 90 seconds by default. This happened in `uninstall.sh` on systemd, and whenever `edgelet-containerd` was stopped before `edgelet`. The microservice starts after the next start of Edgelet. Before, one whose first deployment was interrupted could stay at `starting` for 30 minutes.
- **Upgrade without a version:** when the Controller asks for an upgrade without a version, Edgelet upgrades only to a release that is newer than the installed version. Before, a node with a release candidate such as v1.2.0-rc.3 moved down to the latest release, v1.1.5. An upgrade that names a version still works in both directions.
- **Latest release check:** when the Controller asks for an upgrade without a version, Edgelet looks up the latest release in the repository that `install.sh` on the node downloads from. Before, it always asked the default repository unless `EDGELET_GITHUB_REPO` was set, so the node could report the wrong upgrade readiness.
- **Docker next to Edgelet:** new Docker containers start again after a restart of containerd or a reboot. Before, Edgelet put a link to its own `containerd-shim-runc-v2` in `/usr/local/bin`, with every container engine. Docker's containerd found it first, and with containerd 2.2 and earlier each new container failed, for example with `unsupported protocol`. Edgelet no longer makes this link. At its first start after the upgrade it points an old link to the shim that the packages of the host installed, and Docker needs no restart. It removes the link on a host without another containerd. **Docker or containerd unpacked by hand into `/usr/local/bin`:** an earlier Edgelet replaced their shim, so the link stays and Edgelet logs a warning. Delete the link and install `containerd-shim-runc-v2` of that containerd again. Containers that failed to start during a boot may need a `docker start`. Files and links of your own in `/usr/local/bin` with the name `containerd-shim-runc-v2` or `crun` stay. Before, Edgelet replaced them.
- **Upgrade on Docker and Podman:** after an upgrade, the new version runs. Before, `edgelet version` showed the new version, but the daemon still ran the runtime that was unpacked first. An affected node runs the right version after an upgrade to this version. A rollback or a downgrade to v1.1.5 or earlier with this `install.sh` also starts the right version. The new runtime is unpacked at the first start, as with the embedded engine.
- **Container engine in an upgrade:** `install.sh --upgrade` without `--container-engine` keeps the engine of the node and its `containerEngineUrl`. This includes upgrades from the Controller. Before, the script assumed the embedded engine. On a Docker or Podman node the upgrade then stopped with `Data-plane drain did not verify; binary was not replaced`. With the option, a custom URL was reset to the default. A rollback now also restores an engine that was changed after the install. The first upgrade from v1.1.5 or earlier runs the old script on the node. On a Docker or Podman node, run that upgrade with the `install.sh` of this version, or copy that file to `/usr/share/edgelet/install.sh` before you upgrade from the Controller.
- **Upgrade from v1.1.5:** with the embedded engine on systemd and OpenRC, each microservice starts once after the upgrade. Before, the old Edgelet still ran while `install.sh` stopped the microservices, and it could start one again for a moment. `install.sh` now stops the `edgelet` service first. When the microservices do not stop, it starts the service again and replaces nothing.
- **Upgrade on procd, SysV, Upstart, s6 and runit:** `install.sh` no longer starts a separate `runtime-bootstrap` process next to the daemon, which runs containerd itself on these systems.
- **OpenRC data-plane restart:** `rc-service edgelet-containerd restart` waits until the old data plane has drained, for up to 120 seconds. Before, the new one started while the old one was still stopping microservices that ignore SIGTERM. `EDGELET_CONTAINERD_STOP_SEC` changes the limit; its default was 30.
- **Exec and logs:** exec, microservice log and agent log sessions connect when the Controller URL ends with a slash, as the default `http://localhost:54421/api/v3/` does. Before, the session path had a double slash and the Controller rejected it, while the rest of the agent worked.
- **Provision after deprovision:** `edgelet provision` right after `edgelet deprovision` keeps the new configuration. Before, the deprovision was still cleaning up in the background and deleted the new volume mounts and microservice list, so NATS and the router could not start. Provision now waits for the cleanup, for up to 45 seconds. After that it fails with `cleanup of the previous deprovision is still running`, the API returns 409, and the provisioning key is not used.
- **Provision after a Controller change:** `edgelet provision` right after `edgelet config --a`, or after a change of the secure mode or the Controller certificate, always uses the new settings. Before, it could still send the key to the old address, by default `http://localhost:54421/api/v3/`, and fail with `connection refused`. A second try then worked.
- **Settings changed on the Controller:** a change of the agent settings on the Controller while Edgelet is stopped, restarts or has not polled yet is applied. Before, Edgelet posted its own settings first and the change was lost, also when `edgelet config` or `edgelet provision` ran before the next poll. When settings changed on both sides, the Controller wins. Latitude and longitude are not taken from the Controller. At the first provisioning, and after a deprovision, Edgelet still posts its local settings. A setting without a value on the Controller, such as the time zone, no longer replaces the local value.
- **Daemon stop during deprovision:** if Edgelet stops or crashes before the cleanup of a deprovision has ended, the next start finishes it, including `--purge-volumes`. Before, secrets, tokens, volumes and local containers could stay on the node.
- **Deprovision:** the cleanup also runs when the new local API token cannot be written. Before, containers, secrets and volume mounts stayed on the node. The command still reports the error.
- **Edge Guard:** when the deprovision after a hardware change fails and the node is still provisioned, Edge Guard keeps its stored signature and tries again at the next check. Before, it accepted the changed hardware as the new baseline.
- **DNS after a boot:** the DNS listener on the bridge starts when the first microservice joins the bridge. Before, it could take up to 60 seconds after a boot or after a new provision, and microservices that look up a name at their start failed and restarted. Names from before the reboot are also dropped when no container runs.
- **Reboot without a Controller connection:** the router and other microservices that read their configuration from the Edgelet API start after a reboot while the Controller is unreachable. Before, they stayed down until the Controller could be reached again. On an upgraded node this works from the first sync with the Controller. The database schema moves to version 6, in place.
- **Reboot without a registry connection:** a microservice from the Controller whose container has stopped, for example after a reboot, starts from the image that is on the node when nothing has changed. Before, Edgelet asked the registry first. When the registry did not answer, each microservice waited up to a minute, one after the other. This also changes when a tag such as `latest` is refreshed: a reboot or a single crash no longer downloads a newer image. Edgelet still asks the registry for a new microservice, a changed one, a rebuild, an image that is not on the node, and when the restart fails or the microservice stops again before it has run for 30 seconds.
- **Power loss:** a node that loses power keeps its provisioning, and the files of Secrets, ConfigMaps, models and Knowledge keep their content. Before, a power cut in the first seconds after a change could leave a node unprovisioned or leave empty files, and Edgelet did not repair them. Edgelet now writes these files and every database commit to disk before it continues. At start it also restores Secret and ConfigMap files that are missing or incomplete, and generates the Edgelet API certificates again when they are damaged.
- **Secret and ConfigMap updates:** an update works when a key changes between a file and a directory, and when the clock of the node goes back. Before, the files of the mount could be missing after such an update.
- **Repeated updates:** a changed microservice is updated once. Before, one change could recreate the container up to several times in a row, when the update waited for the image pull of another microservice, or when the Controller sent its list again during the pull. This also happened after a restart of Edgelet during a pull. A further change that arrives during an update is applied right after it.
- **Images given by digest:** a microservice whose image is given by digest, such as `org/app@sha256:...` or `org/app:1@sha256:...`, starts and updates with every container engine. Before, `docker` and `podman` failed with `image not found` after the pull. Scheduled pruning keeps these images.
- **Private registry offline:** when a private registry cannot be reached and only a Docker Hub image of the same name is on the node, a microservice on the embedded engine starts once from this image and stays. Before, the create failed or the container was recreated again and again. When the image of the private registry is on the node too, that one is used. A change of the registry of a microservice is noticed also without a rebuild request.
- **Docker Hub names:** a registry with the URL `index.docker.io` or `registry-1.docker.io` is handled like `docker.io`. Official images work with and without `library/`, for example `alpine:3` and `library/alpine:3`. On the embedded engine, the login of a private Docker Hub registry is used for the pull.
- **Changed image on Docker and Podman:** a microservice gets its new image also when Edgelet missed the rebuild request of the Controller, for example when Docker was not ready yet after a reboot. Before, the old image kept running. This works for containers that this version created. An upgrade does not restart microservices for it.
- **Microservice update on Docker and Podman:** an update no longer removes the old container and then fails with `image not found` when the engine lists the pulled image under another name, for example `docker.io/library/alpine:3` for `alpine:3` on Podman.
- **Microservices on Podman:** a microservice on the bridge network keeps running. Before, Podman reported its network under another name, and Edgelet removed and created the container again and again, about once or twice a minute. The same happened to a microservice on the host network with port mappings, which have no effect there.
- **Same port for TCP and UDP:** with Docker or Podman, a microservice that maps the same port for TCP and UDP, for example port 53, keeps running. Before, Edgelet could take the two mappings for a change and create the container again.
- **Registry login on Docker and Podman:** the login of a registry is used for images of this registry, as on the embedded engine. Host and port of the image name and of the registry URL must match. When the image name starts with another registry host, select the registry entry of that host for the microservice.
- **Restart after a rebuild:** a microservice that was created or rebuilt on a rebuild request of the Controller keeps running when Edgelet restarts. This includes the microservice of the Controller itself. Before, the next restart could stop it and create it again. With Docker or Podman, this can still happen once at the upgrade to this version.
- **Secret and ConfigMap updates after a restart:** a changed Secret or ConfigMap, for example a renewed certificate, reaches the microservices that kept running while Edgelet restarted. Before, they could keep the old files until they were created again. A node that already has old files gets the current ones when Edgelet starts. Microservices are not restarted for this. As before, a mount of a single file changes only when the microservice is created again.
- **Image tag `latest`:** a pre-release, such as `v1.2.0-rc.1`, no longer moves the `latest` tag of the edgelet and debugger images. Only a release does.
- **Hugging Face pulls:** when a pull fails, the next one keeps the files that are complete and continues the one that broke off. Before, it downloaded every file again. The check for free disk space and the progress now work for Hugging Face too: Edgelet did not ask the Hub for the file sizes. **Check the free space of a node before an upgrade:** a pull that would leave less free than `availableDiskThreshold` is now refused, as for OCI registries. All files of one pull now come from the same commit, also when a branch moves during the pull.
- **Model and Knowledge pull during a prune:** a prune no longer removes the layers of a pull that is still running, or a local model that is being pulled. Before, the pull failed at its end and the download was lost. Two pulls that need the same OCI layer now download it once, and the limit of two pulls at a time counts the pulls of the Controller and the CLI together.
- **Disk use:** a model or Knowledge that several microservices use is counted once in `diskUsage`. Before, it was counted again for each of them, so a node could report a disk limit violation that did not exist. A microservice with models or Knowledge no longer causes database writes at every check when nothing changed.
- **Start after a reboot:** microservices now start in parallel, instead of one after the other: up to four from the Controller and up to four from `edgelet deploy` at a time. On a node without a Controller, they start as soon as Edgelet is ready; before, Edgelet waited for its next check, up to 5 seconds. Microservices from the Controller keep the order of their schedule: those with a later schedule start after the ones before them.
- **Number of running microservices:** `runningMicroservices` in `edgelet system status` follows a start or stop within seconds. Before, it could be up to a minute behind, for example 0 right after a start.
- **Microservice tokens after a repeated provisioning:** when a node is provisioned again, for example by a deploy with `potctl` or `iofogctl`, its microservices get a new token at once. Before, Edgelet answered their API requests with 401 until it had loaded all lists from the Controller, which took several seconds. The router of a Controller node started later for this reason.
- **Microservice permissions after an upgrade from v1.1.5 or earlier:** microservices keep their permissions on the Edgelet API at the first start of the new version, if the old version reached the Controller since its last start. Before, Edgelet answered them with 403 until it reached the Controller. On a Controller node this delayed the router.
- **Edge Guard interval set before provisioning:** `edgeGuardFrequency` now stays when it is set on a node that is not provisioned yet, and Edge Guard starts with the provisioning. Before, Edgelet changed it to `0` and then sent this `0` to the Controller, so that Edge Guard stayed off without an error. The value now also stays after a deprovision. **Check `config.yaml` after an upgrade** when a node was deployed with Edge Guard before: the value can still be `0` on the node and on the Controller. Set it again there.
- **Edge Guard false alarms:** Edge Guard now deprovisions a node only when the same part of the hardware differs in four readings within one minute. Before, one reading was enough, so that a USB device that reconnected at the wrong moment, or a read error, took the node down. VLANs and virtual functions of a network card, random Wi-Fi addresses, new disk or network card names after a boot, processors that are turned off, and a Wi-Fi connection that comes up no longer count as a change.
- **Edge Guard hardware sources:** the fingerprint now has the serial and the WWN of NVMe, eMMC and SATA root disks, also below LVM and encryption, the board identity from the device tree, for example of a Raspberry Pi, `/etc/machine-id`, and network cards with any name. At the first check after an upgrade, Edgelet replaces the old baseline and does not deprovision the node.
- **Edge Guard reports:** the log names what changed, with the old and the new value, and the warning on the Controller names the parts, for example `HW signature changed: usbDevices`. When the Controller is not reachable yet, as right after a start, Edgelet tries to send the warning for two minutes before it deprovisions the node. Before, the warning was lost. Edge Guard no longer writes to the database at every check.
- **GPS position from a receiver:** in `dynamic` mode, Edgelet now reads the receiver all the time and reports its newest position. Before, a scan took the oldest data that was waiting, so the position could be minutes old.
- **GPS receiver that is unplugged or starts late:** Edgelet now opens the device again, and GPS works without a restart of Edgelet. Before, it stayed on `DEVICE_ERROR` and the position from the IP address. Data from a receiver, or unplugging it, also no longer stops Edgelet or reloads its configuration. A reload no longer leaves the device open a second time, and an incomplete line from a receiver no longer blocks GPS.
- **GPS status and coordinates:** a missing device gives `DEVICE_ERROR` from the start. An IP lookup that is still running no longer replaces coordinates that were set by hand, and the first position after a start is also sent when the Controller is connected. With `gpsScanFrequency: 0`, `dynamic` mode does not read the device and has the status `OFF`.
- **GPS position on the Controller:** a position that could not be sent, or that was found while the Controller was not connected, is now sent at a later poll. Before, the Controller kept the old position until the node moved. Coordinates that are set on the Controller for `manual` mode now reach the node. In `dynamic` mode, Edgelet sends a position after a movement of 10 meters, and smaller changes at most once an hour. Before, a receiver that stood still could cause a request with every scan.
- **GPS position after a reload or restart:** in `auto` and `dynamic` mode, Edgelet keeps the last position until it finds a new one. Before, it reported the coordinates in `config.yaml`, by default `0,0`, also to the Controller. A change to `manual` mode without coordinates also keeps the last position. Coordinates with `NaN` are refused.

### Changed

- **Default time zone:** a node without `timeZone` in `config.yaml` uses `Etc/UTC`, the default of the Controller. Before, it used `Europe/Istanbul` until the Controller sent its settings after a change there, for example a second deploy of the same agent. With `containerEngine: edgelet`, that change replaced the containers of the microservices. **Before an upgrade:** to keep another time zone, set the same `timeZone` in `config.yaml` and in the configuration of the agent on the Controller. Otherwise, with `containerEngine: edgelet`, the microservices of such a node restart once after the upgrade, except those that set `TZ` themselves. With Docker and Podman, a microservice gets the new time zone when its container is created again.
- **Download size:** the Linux binary is about 2 MB smaller than in v1.1.5, because the embedded runtime is compressed more. The unpacked files are the same.
- **CPU use of embedded containerd:** a node with running microservices needs much less CPU. Embedded containerd no longer reads the CPU use of every container each second and the disk use of every container every two minutes; nothing in Edgelet used these figures. The usage of microservices that Edgelet reports is not affected. Tools that read CRI statistics from the containerd socket of Edgelet, such as `crictl stats`, can show old disk use and no CPU rate on the first read. `docs/edgelet/container-engine.md` shows how to turn the background collection on again.
- **CPU use of microservice checks:** Edgelet sends embedded containerd fewer requests when it checks its microservices.
- **CPU use of usage reports:** with `containerEngine: edgelet`, Edgelet reads the CPU and memory use of its microservices from their cgroups. Before, it asked embedded containerd and the shim of every microservice every 10 seconds. The reported values and how often they are read stay the same. If a cgroup cannot be read, Edgelet asks containerd as before.
- **CPU use and disk writes of an idle node:** with embedded containerd, Edgelet compares every microservice with its configuration every 5 minutes instead of every minute. Events from containerd still report a stopped or removed container at once, and Edgelet still looks every minute for microservices that do not run. With Docker and Podman, the full check stays at every minute. A check of a locally deployed microservice that finds no change no longer writes to the database.
- **Memory use:** with `containerEngine: edgelet`, microservices share four containerd shims instead of having one each. A node with 20 microservices needs about 65 MiB less memory. When a shim ends unexpectedly, all microservices that share it start again, not only one. The router, NATS, the Controller and WebAssembly microservices keep a shim of their own. Microservices that run during an upgrade keep their shim until their next start.
- **System call filter:** with `containerEngine: edgelet`, microservices that are not privileged now run with the default seccomp filter of containerd, as with Docker. Before, they ran without a filter. This also applies to existing nodes after an upgrade: a microservice that keeps running gets the filter when it is created again. A microservice that needs a blocked system call then fails with `Operation not permitted`. To turn the filter off for the whole node, set `seccompDefault: "off"` in `config.yaml`, restart `edgelet`, and create the microservice again.
- **One service:** `edgelet` is the only service, also with `containerEngine: edgelet` on systemd and OpenRC. It runs embedded containerd, and `edgelet-containerd` is gone. `install.sh --upgrade` stops and removes the second service. Microservices keep running in this move when the installed version shows `workload handover: yes`. WebAssembly microservices whose shim cannot be taken over restart once. From v1.1.5 and earlier, each microservice restarts once. An upgrade from the Controller runs the script that is on the node, so a node with an older script keeps both services until the next upgrade; Edgelet works with both. Settings for the second service, such as a proxy in a drop-in, no longer apply; move them to `edgelet`. The script names the files.
- **Service stop:** with `containerEngine: edgelet`, `shutdownPolicy` is now `leave-running` by default, as with Docker and Podman. A stop or restart of `edgelet` leaves microservices running, and the next start takes them over. To stop them too, run `edgelet shutdown --drain` right before the stop, or set `shutdownPolicy: drain-all`. Before a backup of volumes, stop them this way.
- **Host shutdown:** with `containerEngine: edgelet`, microservices are stopped cleanly when the host shuts down or reboots, whatever `shutdownPolicy` says. This works on systemd, OpenRC, procd, SysV, Upstart and runit, not on s6.
- **Upgrade and rollback:** `install.sh --drain` stops microservices before the change. Without it, they are stopped only when one of the two versions cannot hand them over, or when the engine changes. If they do not stop, nothing is replaced. An upgrade keeps the previous service files in `/usr/share/edgelet/previous-service/`, and a rollback puts them back, also those of a version with two services. An upgrade that is run again after a failure, or for the same binary, keeps the rollback point. The script keeps the new binary under `/var/lib/edgelet` before it installs it, so an upgrade also works when `/tmp` is mounted `noexec`.
- **Install scripts on the node:** at each start, Edgelet replaces `/usr/share/edgelet/install.sh` and `uninstall.sh` with those of its own version, so that an upgrade from the Controller uses the current script. The `GITHUB_REPO` line is kept. If the script on the node has no such line, the address is taken from `EDGELET_GITHUB_REPO` in `/usr/share/edgelet/flavor.env`. If that value is not a repository name, `install.sh` is not replaced and the log says so. Other local changes to these files are lost.
- **SBOM tooling:** `licensegen` uses license-gen v1.0.1, which recognises the Unlicense text. `github.com/mndrix/tap-go` is now listed as Unlicense.
- **Base images:** the digest pin of `golang:1.27.5-trixie` in `Dockerfile` and `build/Dockerfile.embedded` is refreshed. The Alpine pins are already current.
- `make vulncheck` and `make security-code` now install the pinned govulncheck (v1.11.0) and gosec (v2.30.0) on every run, so both are always built with the Go in use. A copy left over from an older Go could not load Go 1.27 packages. `make lint` reinstalls golangci-lint when the binary is not v2.16.0. gosec was unpinned (`@latest`) in the Makefile, `ci-kube.yml` and `scripts/quality-linux.sh`; `scripts/lint.sh` now leaves the install to `make lint`. Applies to the kube module targets too.
- **Secret and ConfigMap mounts:** every user in a container can read a mounted Secret or ConfigMap file and run a mounted script, and only the user that runs Edgelet, normally root, can change it. Before, a microservice that runs as a non-root user could also edit a mounted file in place; such a microservice must now copy the file to a volume first. Files that are already on a node get the new modes when Edgelet starts.
- **Model and Knowledge pull from OCI registries:** a layer that is a plain file, such as a GGUF file, now takes its space on disk once instead of twice, and is written once. The free space check now also counts the unpacked files of a tar layer. A microservice with a writable mount can change the stored layer. So Edgelet checks a stored layer before another pull uses it, and downloads it again if it was changed. Models that are already on a node keep their two copies until the next pull of a new version.

## [v1.1.5]

### Fixed

- **Windows Controller CA:** a `controllerCert` set to a Windows path (`C:\...`, `C:/...`, `.\...` or `\\server\share\...`) is read as a file. Before, Edgelet parsed it as base64 or PEM, found no certificate and ignored the CA, and it skipped fetching the CA from the Controller. When `config.yaml` doesn't set `controllerCert`, the default on Windows is now `%ProgramData%\Edgelet\config\cert.crt`, next to `config.yaml`, instead of the Linux path `/etc/edgelet/cert.crt`. Linux and macOS are unchanged.
- **Edgelet API reference:** the OpenAPI spec now describes `POST /v1/runtime/drain`.
- **Release build:** the Linux release jobs generate the per-binary SBOM again. The cloned containerd and crun sources under `build/src` now sit outside the edgelet module, so the SBOM generator no longer loads their Go packages.
- **Docs:** the Docker minimum for `containerEngine: docker` is Docker 27.3, the first release with Docker API 1.47, which Edgelet uses. The docs gave 26.10, a version that does not exist.

### Changed

- **SBOM tooling:** `licensegen` is now a thin program on the shared license-gen v1.0.0 library (`github.com/Datasance/license-gen`). It keeps its own collectors for the embedded runtime components and the `-release` mode. `SBOM.md` and `LICENSE-3RD-PARTY.md` are unchanged. In `sbom.cdx.json` and `sbom.spdx.json` only the tool name and version and the document IDs change.
- **Model and Knowledge pull:** an OCI blob is fingerprinted while it is saved, instead of being read again from disk afterward. A raw file is cloned into `content/` when the disk supports that, and copied when it does not. Compressed tar layers unpack with a faster gzip reader.
- **macOS builds:** the darwin binaries need macOS 13 or later, the minimum for Go 1.27.
- **Build tooling:** golangci-lint is pinned to **v2.16.0** and govulncheck to **v1.11.0**, the releases that work with Go 1.27 modules.

### Security

- **Local API before joining a Controller:** on a node that has not joined a Controller, or has left it, the Edgelet API on port 54321 now accepts only a token that Edgelet itself signed, such as the one in `/etc/edgelet/edgelet-api`. Before, it did not check the signature in this state, so anyone who could reach the port, also from the node itself or from a container, could control the node. A node is not affected while it is joined to a Controller. All earlier versions are affected. Upgrade nodes that run without a Controller, and until then close the port to other machines. If the port of such a node was open to a network that you do not trust, check the node for microservices and settings that you do not know. The `edgelet` command and `potctl` work as before. A script that calls the API on such a node has to read the token from the file again after a restart of Edgelet.
- **Go toolchain:** Edgelet, edgelet-kube and the SBOM generator build with **Go 1.27.5**. CI, release, CodeQL, govulncheck and the Linux Docker gates use the same version. This clears [GO-2026-7037](https://pkg.go.dev/vuln/GO-2026-7037), [GO-2026-7039](https://pkg.go.dev/vuln/GO-2026-7039) and [GO-2026-7049](https://pkg.go.dev/vuln/GO-2026-7049), and the standard-library part of [GO-2026-7051](https://pkg.go.dev/vuln/GO-2026-7051) and [GO-2026-7052](https://pkg.go.dev/vuln/GO-2026-7052). Their `golang.org/x/net` part still needs a module update. Regenerated `SBOM.md`, `LICENSE-3RD-PARTY.md`, `sbom.cdx.json` and `sbom.spdx.json`.
- **Go dependencies:** Edgelet and edgelet-kube use `golang.org/x/net` **v0.64.0**, which fixes the `golang.org/x/net` part of [GO-2026-7051](https://pkg.go.dev/vuln/GO-2026-7051) and [GO-2026-7052](https://pkg.go.dev/vuln/GO-2026-7052). The update also moves `golang.org/x/crypto` to **v0.60.0**, `golang.org/x/sys` to **v0.50.0**, `golang.org/x/term` to **v0.48.0**, `golang.org/x/text` to **v0.44.0** and `golang.org/x/sync` to **v0.25.0**. `go.mod` no longer lists `github.com/xeipuuv/gojsonschema` as a direct requirement; edgelet code does not import it. No edgelet API changes. Regenerated the SBOM files.
- **edgelet-kube:** the indirect `github.com/google/cel-go` dependency is at **v0.30.0**, which fixes [GO-2026-6094](https://pkg.go.dev/vuln/GO-2026-6094) (GHSA-gcjh-h69q-9w9g). `make vulncheck-kube` and the edgelet-kube CI now run govulncheck on the kube module. [GO-2025-3521](https://pkg.go.dev/vuln/GO-2025-3521) and [GO-2025-3547](https://pkg.go.dev/vuln/GO-2025-3547) in `k8s.io/kubernetes` have no fixed version and are listed as exceptions in `SECURITY.md`.
- **Container images:** the `golang` builder in `Dockerfile` and `build/Dockerfile.embedded` is pinned to the current `1.27.5-trixie` index digest. The `alpine:3.22` and `alpine:3.24` pins were already at their tags' current digests and are unchanged.

## [v1.1.4]

### Fixed

- **Image pull:** when a new image cannot be downloaded, a workload that is already running stays up, and a workload that has not started stays queued. Status keeps that real state and sets `imagePullStatus` to `failed`, with the registry error in `errorMessage`. Edgelet retries on the existing 10-second to 5-minute delay until the pull succeeds or the image changes. A rebuild tries once immediately. The controller container is not stopped when its new image is not on the machine.
- **Model and Knowledge pull:** a registry host in `spec.repo` is the registry that is contacted. `docker.io/org/name` with the Docker Hub registry is pulled once. `ghcr.io/org/name` with registry id 1 is pulled from GHCR over normal HTTPS, without that row's credentials or TLS settings. A path with no host still uses the selected registry. A Hugging Face registry strips its own host and rejects a different host. A URL scheme in `spec.repo` is still rejected.
- **Container update:** an image change or rebuild pulls once while the current container is still running. After that container is stopped, create and start use the image already on disk and do not pull again.
- **Edgelet engine:** a container whose task is gone is classified from the CRI state. `CONTAINER_EXITED` is `EXITING` and recreated under the normal crash backoff, including a crash while NATS or DNS is briefly down. `CONTAINER_RUNNING` stays running. A container that has never started still starts in place.
- **Edge Guard:** a NIC that was locked up and later loses carrier (`1` to `0` or `unknown`) is logged locally and does not deprovision the agent, so a modem or peer outage leaves the node provisioned. A locked-down port becoming up, a new or removed MAC, and a USB change still deprovision. The TPM PCR file is not part of the identity hash. The first attestation after upgrade stores a new link lock and does not deprovision.
- **Startup DNS:** the static fat daemon looks up names with Go instead of glibc `getaddrinfo`. On a host whose `nsswitch.conf` uses `myhostname` or `resolve` (systemd-resolved), the static binary loaded those host NSS modules and died at startup with `SIGFPE` before the supervisor finished opening the database. `/etc/resolv.conf`, the resolved stub, `/etc/hosts`, the controller URL, and registry hostnames resolve as before. The `*.svc.bridge.local` names are still written into containers by Edgelet.
- **Version banner:** the daemon startup line in `journalctl` and `systemctl status` prints the linked tag once (`v1.1.4`). It was prefixing a second `v`. `edgelet version` is unchanged.

### Changed

- **Embedded runtime:** containerd fork **v2.3.7-k3s1**, cri-api **v1.37.2-k3s1**, crun **1.30.1**, and k3s-root **v0.15.4**, matching the current k3s tree.
- **Security / vulncheck:** bump `golang.org/x/net` to **v0.62.0** (with `golang.org/x/crypto` **v0.58.0** and `golang.org/x/text` **v0.43.0**) for **GO-2026-6866** and **GO-2026-6860**. Bump `github.com/klauspost/compress` to **v1.20.3** for **GHSA-fpmh-frq8-7rj8**. Bump `oras.land/oras-go/v2` to **v2.7.0** for the auth and file-store fixes; private bearer token realms stay allowed. Bump indirect `github.com/go-jose/go-jose/v4` to **v4.1.6** for **GHSA-4w3g-jfj2-cw2q**, **GHSA-vvm8-gf78-28g4**, and **GHSA-mgcc-cww5-fp2q**. These are on the Linux OCI image-encryption path (`ocicrypt` JWE).
- **Go dependencies:** `golang.org/x/sync` **v0.24.0**. No edgelet API changes. Regenerated `SBOM.md`, `LICENSE-3RD-PARTY.md`, `sbom.cdx.json`, and `sbom.spdx.json`.
- **Go 1.26.11** minimum (see `go.mod`). CI and the govulncheck workflow use the same toolchain. Clears [GO-2026-6859](https://pkg.go.dev/vuln/GO-2026-6859) ( HTTP/1 server crash due to MaxBytesReader header race in `net/http`). 
- Image digests refreshed for `golang:1.26-trixie`.
- **Security / vulncheck:** bump indirect OpenTelemetry modules to **v1.47.0** (`otel`, `otel/metric`, `otel/trace`, `otel/sdk`, `otel/sdk/metric`, `otel/log`) for **GHSA-q7gw-24fr-5p69**. No edgelet API changes.
- **Go dependencies:** `github.com/bmatcuk/doublestar/v4` **v4.10.4**, `modernc.org/sqlite` **v1.61.0** (with `modernc.org/libc` **v1.79.0**). No edgelet API changes.

## [v1.1.3]

### Added

- Microservices accept `supplementalGroups`, a list of numeric host group IDs, on 
local deploy and on controller-managed workloads. A non-root process can join the 
group that owns a device node. Omitting the field leaves existing workloads 
unchanged. Changing the list recreates that workload.
- Software bill of materials. The repository root carries `SBOM.md`, `LICENSE-3RD-PARTY.md`, `sbom.cdx.json`, and `sbom.spdx.json` for the source tree. Each published binary also ships `edgelet-<os>-<arch>[.exe].cdx.json` and `.spdx.json` with that binary's SHA-256. Linux release SBOMs include the staged embed file hashes. `portainer/pause` is pinned to index digest `sha256:df6d2fb5cff97c4070a12953a34a56422879f1e02b43400f1caf1cbd530458b1`; the CRI sandbox ref stays `portainer/pause:latest`.

### Changed

- Controller exec sessions accept a resize control frame, `{"type":"resize","cols":N,"rows":M}` (columns 2–4096, rows 1–4096). The resize waits until the shell has started, and a later size replaces one still in progress. The `close` control command is unchanged.

### Fixed

- When a controller exec shell finishes or errors, remaining output is sent before an exec close frame, so the client can restore the local terminal. The close frame is not written into the shell.

## [v1.1.2] - 21-10-2026

### Added

- **ControlPlane issuer CA:** optional `spec.auth.issuerCa` accepts the standard base64 of a PEM CA or a concatenated PEM bundle and sets `OIDC_ISSUER_TLS_BASE64_CA` on the controller container. An external HTTPS issuer signed by that private CA can be trusted with certificate checks left on. The field is redacted in `edgelet controlplane get --manifest`. The controller image must honor `OIDC_ISSUER_TLS_BASE64_CA`.

### Changed

- **Security / vulncheck:** bump indirect `github.com/moby/sys/user` to **v0.4.1** for **GO-2026-6686** (unbounded parsing of user and group database files during image pull).
- **Go dependencies:** `github.com/bmatcuk/doublestar/v4` **v4.10.3**, `golang.org/x/sys` **v0.49.0**, `golang.org/x/term` **v0.47.0**. No edgelet API changes.
- **Go 1.26.10** minimum (see `go.mod`). CI and the govulncheck workflow use the same toolchain. Clears [GO-2026-6809](https://pkg.go.dev/vuln/GO-2026-6809) (`crypto/x509` distrust of compromised intermediate certificates). 
- Image digests refreshed for `golang:1.26.10-trixie`.

## [v1.1.1] - 13-10-2026

### Changed

- **Toolchain:** Go **1.26.9** in `go.mod`, CI workflows, Dockerfiles, `scripts/version.sh`, and the Linux quality and test scripts. Image digests refreshed for `golang:1.26.9-trixie`, `alpine:3.22`, and `alpine:3.24`.
- **Security / vulncheck:** stdlib fixes in Go **1.26.9** for **GO-2026-6599**, **GO-2026-6600**, **GO-2026-6604**, **GO-2026-6605**, **GO-2026-6607**, **GO-2026-6608**, and **GO-2026-6613**; bump `golang.org/x/net` to **v0.60.0** (with `golang.org/x/crypto` **v0.57.0** and `golang.org/x/text` **v0.42.0**) for **GO-2026-6603**, **GO-2026-6610**, **GO-2026-6611**, **GO-2026-6612**, and **GO-2026-6617**.
- **Go dependencies:** `github.com/klauspost/compress` **v1.20.1**, `github.com/shirou/gopsutil/v4` **v4.26.9**, `modernc.org/sqlite` **v1.60.1** (with `modernc.org/libc` **v1.77.1**). No edgelet API changes.
- **Moby SDK (docker/podman engine):** bump `github.com/moby/moby/client` to **v0.6.2** and `github.com/moby/moby/api` to **v1.56.1** (indirect `github.com/docker/go-connections` **v0.8.2**). Drop the unused `github.com/docker/distribution` replace and the `github.com/moby/moby` v28.5.1 / v28.5.2 excludes. No edgelet API changes.

### Fixed

- **GPS dynamic mode:** NMEA longitude now uses three degree digits, so a fix such as `02903.44495,E` is stored near 29.06° E instead of 17.06° E. Each scan drains the serial buffer and keeps the latest valid `RMC` or `GGA`. A live receiver with no satellite fix reports `gpsStatus` `NO_FIX` and keeps the last device coordinates, without an IP lookup. The controller GPS post runs only when the 5-decimal coordinates change.

## [v1.1.0] - 26-09-2026

### Changed

- **Go dependencies:** patch/minor bumps — `github.com/bmatcuk/doublestar/v4` **v4.10.2**, `github.com/klauspost/compress` **v1.20.0**, `golang.org/x/sys` **v0.48.0**, `golang.org/x/term` **v0.46.0** (no edgelet API changes required).

### Fixed

- **Edgelet engine healthchecks:** probe exec now matches Docker healthcheck I/O (no TTY, closed stdin, stdout and stderr captured) and runs as the container user. Fixes false **unhealthy** results for probes such as `clickhouse-client` on hardened images where the same command succeeds under `docker run --health-cmd` or `edgelet ms exec`. Failed probes log captured output in addition to the exit code.

## [v1.1.0-rc.8]

### Changed
- **Go dependencies:** patch/minor bump, `modernc.org/sqlite` **v1.59.0**.

### Fixed

- Reconcile no longer clears microservice CPU and memory in status sent to the controller; the last usage sample is kept until the usage refresh loop updates it.

## [v1.1.0-rc.7]

### Fixed

- A local bind-path recreate is saved before the old container is removed, so the delete wake does not start a second container or keep the previous mount.

### Changed

- Idle workloads are not inspected every few seconds while the containerd event stream is healthy
- A container exit, OOM, delete, or start reconciles that workload immediately
- If the event stream is down, inspection returns to the previous periodic check until the stream is healthy
- A spec change, a local deploy, or a catalog item becoming ready or failed reconciles the affected workloads without a full scan
- A full compare still runs about once a minute
- CPU and memory figures refresh on their own schedule, about every 10 seconds
- Existing containers keep working; they are not recreated just to store a new apply label
- Controller and manual fat OTA succeed on hosts where `/run` is mounted `noexec` (drain staging under the data directory)
- Failed controller OTA attempts leave output in `/var/log/edgelet/ota-install.log`

## [v1.1.0-rc.6]

### Changed

- **Public address:** fog status `ipAddressExternal` is filled in memory from `https://ipv4-check-perf.radar.cloudflare.com/api/info` (`ip_address`) after startup and after a successful config reload. It is not written to `config.yaml`. A failed lookup keeps the previous value.
- **GPS AUTO:** coordinates come from that same lookup (`latitude`, `longitude`) instead of `http://ip-api.com/json`. `MANUAL`, `OFF`, and a working `DYNAMIC` device are unchanged.
- **Host DNS names:** `edgelet.default.svc.bridge.local`, `host.docker.internal`, and `host.container.internal` resolve to the edgelet bridge gateway (`172.18.0.1` on `172.18.0.0/16`). If that gateway cannot be derived, the network-manager interface address is used. These names do not use `ipAddressExternal`.
- **Linux unit tests:** `make test-linux` and `make quality-linux` also run `CGO_ENABLED=0 go test -short -tags 'linux,!cgo'`, the same non-cgo pass as the embed CI jobs. `make test-linux-race` skips that pass because the race detector requires cgo.

### Fixed
- **Volume holder tests:** the flock helper stays alive when tests are built with `CGO_ENABLED=0`. Embed CI no longer reports a deadlock and an empty holder list. Volume reconcile behavior is unchanged.
- **Data-plane drain during reconcile:** while a data-plane drain is in progress, the edgelet engine returns before `RunPodSandbox` instead of creating a sandbox. Catalog and local reconcile retry that pause on the next monitor tick. It does not increment `restartCount` and it is not stored as a crash. Docker and Podman are unchanged.
- **Drain retry:** if a CRI list or delete fails, or a labeled container or sandbox remains, quiesce retries until the existing shutdown grace deadline. Each stop uses the time left on that deadline. A volume-tree holder that survives SIGKILL still fails verify immediately. A drain that does not verify still leaves containerd running and does not reap shims.
- **WASM shim log:** before the first wasm shim `-info`, the data plane creates `/var/lib/edgelet-containerd/shim-log/log` (directory `0750`, file `0600`) and uses that directory as its working directory. The shim opens the relative file `log` and does not create it. An existing symlink is rejected.

## [v1.1.0-rc.5]

### Changed

- **Data-plane stop:** drains labeled workloads through CRI while containerd is still up, without the local API socket. After graceful stop, it removes labeled containers and pod sandboxes so containerd does not restore exited catalog workloads (for example WASM runtimes) before shim reap.
- **Fat OTA:** drain and verify before replacing the binary or restarting the data plane, using `edgelet runtime drain --direct` on the staged thin binary while control is still up. Thin OTA (matching ready embed hash) leaves the data plane running.
- **Ready embed:** current counts as installed only when the fat binary is present. An incomplete extract directory does not skip a data-plane restart.
- **Linux thin binary:** `runtime drain --direct` execs the embedded fat runtime for quiesce so the thin wrapper stays within the existing size limit.
- **Agent `cpuLimit`:** maximum raised from **100** to **400** (default **80** unchanged); limit is stack CPU in cores×100, same unit as **`cpuUsage`**.
- **`edgelet system status` (human):** host memory and disk capacity fields print as **GiB/MiB**; **`systemTotalCpu`** prints two decimal places. Edgelet stack CPU prints as **core count** (not host `%`); stack memory as **MiB**; **`diskUsage`** as **MiB/GiB (edgelet data)**. Human output hides duplicate **`cpuUsage`** / **`memoryUsage`** when stack totals are present. **`PUT status`** and controller JSON keep numeric wire values (GiB for `diskUsage`, per-core scale for CPU).
- **`GET /v1/system/status` (local JSON):** stack breakdown keys are **`agentCpu`**, **`runtimeCpu`**, **`edgeletStackCpu`** (float **cores**) and **`agentMemory`**, **`runtimeMemory`**, **`edgeletStackMemory`** (int **bytes**). Replaces local-only **`agentCpuPercent`**, **`*MemoryMiB`**, and **`edgeletTotal*`** names. **`cpuUsage`**, **`memoryUsage`**, and **`diskUsage`** remain controller-shaped aliases on the local route.

### Added

- **Host capacity on status:** `PUT status` and `GET /v1/system/status` include **`systemCpus`** (logical CPU count), **`systemTotalMemory`** and **`systemAvailableMemory`** (bytes), and **`systemTotalDisk`** and **`systemAvailableDisk`** (bytes for the filesystem containing configured **`diskDirectory`**). **`systemTotalCpu`** remains host CPU utilization 0–100%, not core count.
- **Host OS on status:** **`systemOs`** (family, e.g. `linux`), **`systemOsVersion`** (distro/release display string), and **`systemKernelVersion`** (Linux kernel release; **`""`** on non-Linux). Sampled once at daemon start from host `os-release` / gopsutil; same keys on controller **`PUT status`** and local **`GET /v1/system/status`**. Controller handoff: [docs/edgelet/CONTROLLER-HANDOFF-STATUS-HOST.md](docs/edgelet/CONTROLLER-HANDOFF-STATUS-HOST.md).

### Fixed

- **Host OS status:** `systemOs` is GOOS family (`linux`, not distro `ID`); `systemOsVersion` prefers `/etc/os-release` **`PRETTY_NAME`**; `systemKernelVersion` is populated on all Linux distros (not only when `systemOs` was literally `linux`).
- **Incomplete drain:** a drain that does not verify does not reap shims. Failed verify aborts the upgrade and leaves the installed binary in place.
- **Volume in use:** reconcile will not start a second container on a volume still held by a host process. Volume data is not deleted to recover a leftover process.
- **Catalog data-plane restart:** stopping or restarting `edgelet-containerd` no longer leaves Spin or Edgelet WASM workloads in a state where shim reap kills the runtime while containerd still owns the task.
- **Labeled release order:** a pod sandbox is removed only after its container delete succeeds. An exited container is not stopped again through CRI, avoiding torn sandbox metadata on a later stop.
- **Data-plane during drain:** volume force-kill and orphan shim reap skip the live containerd child, `runtime-bootstrap`, and shims still attached to the edgelet containerd socket.
- **Data-plane self-heal:** if the embedded containerd child exits unexpectedly, `runtime-bootstrap` logs and exits with status 1 so systemd `Restart=always` starts a new data plane. A drain that does not verify clears the drain hold, leaves containerd running, and keeps the unit in its signal loop instead of exiting.

## [v1.1.0-rc.4]

### Added

- **Knowledge artifacts:** first-class `kind: Knowledge` — deploy, async pull (Hugging Face Hub datasets and generic OCI/ORAS), inspect, remove, and prune. CLI `edgelet knowledge`. EdgeletAPI `/v1/knowledge*` (mass noun). Artifacts live under `{diskDirectory}/knowledge/`, not the Model store or the container-engine image store. Operator guide: [docs/edgelet/knowledge.md](docs/edgelet/knowledge.md).
- **Hugging Face datasets:** Knowledge + registry `type: hf` always uses the Hub dataset API (`/api/datasets/…`). Model HF pull still uses `/api/models/…`.
- **Schema v4:** in-place SQLite upgrade for knowledge tables (`local_knowledge`, `controller_knowledge`, `knowledge_refs`) and the microservice `knowledge` catalog column. Backup `edgelet.db` plus `{diskDirectory}/knowledge/` before upgrading from schema v3.
- **Microservice knowledge catalog:** `spec.knowledge.bindPath` plus `items[].name` mounts Ready knowledge files at `{bindPath}/{name}/`. Start waits until every `spec.models` item **and** every `spec.knowledge` item is Ready. A microservice may bind both catalogs. `knowledge rm` is refused while a microservice still binds the name.
- **Fleet knowledge:** controller `getChanges` `knowledge` plus `GET knowledge` (uuid + name). Fog status `knowledgeStatus` lists local and managed knowledge with `source`; local items omit `uuid`. `activeKnowledge` is the managed fleet count.
- **Catalog-only updates:** `getChanges` `microserviceKnowledge` reuses `GET microservices` (one GET when `microserviceList` is also true). Item add/remove with the same bind path stays in-place; a not-Ready add keeps the running projection until Ready.

### Changed

- **Fog catalog clocks:** `modelLastUpdate` is Unix milliseconds, the same unit as `knowledgeLastUpdate` and the other fog status timestamps (`lastStatusTime`, `volumeMountLastUpdate`). Model row times in SQLite stay Unix seconds; the posted value is scaled.
- **Scheduled prune:** `pruningFrequency`, disk-threshold ticks, `edgelet knowledge prune`, and controller `getChanges.prune` also delete unused unbound local Knowledge (plus unused local models and dangling images on the prune flag). Unbound managed Knowledge stays. `edgelet system prune` still does not prune Knowledge.
- **Watchdog:** when `watchdogEnabled` is on, Edgelet deletes all local Knowledge and refuses local `kind: Knowledge` apply. Managed Knowledge is unchanged.

## [v1.1.0-rc.3]

### Added

- **Persistent volume ledger:** SQLite schema v3 records `VOLUME` ownership. Default is **private** (per UUID under `{diskDirectory}/volumes/data/{uuid}/{name}/`). Opt-in `scope: shared` is a node-global name under `{diskDirectory}/volumes/shared/{name}/` for local and controller-managed microservices. Backup `edgelet.db` plus `volumes/data/` and `volumes/shared/` before upgrade. Existing on-disk trees seed as private.
- **Volume reclaim:** `edgelet volume ls|rm|prune` and EdgeletAPI `/v1/volumes*` (`DELETE /v1/volumes/{uuid}` private; `DELETE /v1/volumes/shared/{name}` / `volume rm --shared`). Orphan prune is dry-run unless `--yes`; a 24h grace applies unless `--force`. Mounted paths refuse even with `--force`. Admin RBAC: `volumes` (`get` / `delete`), `volumes/prune` (`create`).
- **Projected signing JWK:** managed microservice service-account mounts include `edgelet.jwk` (public Ed25519 JWK: `kty`, `crv`, `alg=EdDSA`, `x`) beside `token` and `ca.crt`, so on-node workloads can verify peer service-account JWTs without reading the key from their own token claims.

### Changed

- **VOLUME retain:** persistent `VOLUME` data is kept across OTA, drain, crash, recreate, microservice delete, and deprovision. `pruningFrequency`, disk-threshold prune, and start-up prune no longer delete `volumes/data/` or `volumes/shared/`.
- **system prune:** `volumes` and `all` do not destroy persistent volume data; reclaim with `edgelet volume prune`.
- **Deprovision:** default (including controller `delete-node`) preserves both volume trees. `deprovision --purge-volumes` destroys workload volumes only (shared only if no remaining consumers; never control-plane). `controlplane delete` removes controller DB/log volumes. `BIND` host paths are never deleted; `scope` on BIND is ignored.
- **Pruning log module name:** structured logs and journald use module **`Edgelet Pruning Manager`** instead of **`Docker Pruning Manager`**. Behavior is unchanged (all container engines); only the log `module` field changed. Filter old entries with either name during upgrade.

### Fixed

- **Fat embed extract prune:** after a successful `edgelet daemon` extract, `/var/lib/edgelet/data/<hash>/` trees other than `current` and `previous` (and the running fat binary’s tree, if it still lives under `data/`) are removed. Coordinated rollback can still reuse `data/previous`. Older leftover extracts are no longer kept unbounded.
- **Scheduled image prune keep-set:** `pruningFrequency` and disk-threshold prune keep images used by running workloads (including local deploys and CRI pause images still in use) and images listed for local-deployed microservices, not only controller-managed desired state.
- **Frequency prune is ticker-only:** enabling or changing `pruningFrequency` (including daemon start with frequency already set) no longer runs an immediate image prune. The next automatic image prune is the frequency tick, disk-threshold prune, or an explicit `system prune` / controller prune.

## [v1.1.0-rc.2]

### Added

- **Microservice last-error extras:** fog `PUT status`, local inspect, and `edgelet ms inspect` include `lastError`, `lastErrorAt` (unix ms), and `restartCount` when set. Older controllers ignore unknown keys. `lastError` is not cleared on recovery; `restartCount` resets on rebuild.

### Changed

- **Crash text durability:** microservice `errorMessage` stays populated through STARTING and brief RUNNING after a crash. Current `errorMessage` is sent as `""` only after 30 seconds of continuous RUNNING for the same container generation.
- **Docker/Podman exit text:** when a container is not healthily running, status includes `exitCode=`, `oomKilled=`, and engine `error=` (OOM is reported even if the engine still maps the state as running). The embedded engine keeps `CRI reason=…`.
- **Restart-loop detection:** `STUCK_IN_RESTART` counts actual restarts (RUNNING→EXITING, failed start, crash-driven recreate), not 5-second status polls. Threshold is still 10 restarts in 10 minutes.
- **Crash recreate backoff:** crash-driven recreate and lifecycle task retries wait 10s, 20s, … up to 5 minutes. Operator `rebuild`, catalog becoming Ready, and one CRI non-restartable recreate skip the delay. During the wait, status stays the real runtime state.

## [v1.1.0-rc.1]

### Added

- **Model artifacts:** first-class `kind: Model` — deploy, async pull (Hugging Face Hub and OCI), inspect, remove, and prune. CLI `edgelet model`. EdgeletAPI `/v1/models*`. Artifacts live under `{diskDirectory}/models/`, not the container-engine image store. Operator guide: [docs/edgelet/models.md](docs/edgelet/models.md).
- **Registry `type`:** `oci` (default) or `hf`, plus optional `ca` and `insecure`. Image pull and microservice images accept `oci` only.
- **Built-in Hugging Face Hub:** local registry id **3** (`https://huggingface.co`, `hf`). Built-in ids **1–3** cannot be edited or removed. First user-created registry id is **4**.
- **Schema v2:** in-place SQLite upgrade for model tables, registry `type` / `ca` / `insecure`, catalog bind, expanded container columns, and fleet RuntimeClass rows (`controller_runtime_classes`, applied `source`). Backup `edgelet.db` before upgrading from schema v1.
- **Microservice catalog bind:** `spec.models.bindPath` plus `items[].name` mounts Ready model files at `{bindPath}/{name}/`. Start waits until every item is Ready; add/remove/re-pull is in-place; `model rm` is refused while a microservice still binds the name.
- **Container fields:** `entrypoint`/`commands` (omit or `[]` = image default), `cpus`, memory reservation/swap, `shmSize`, `tmpfs`, `sysctls`, `ulimits`, `devices`, `runAsGroup`, `workingDir`, `readOnlyRootFilesystem`. Local `healthCheck` and `annotations` are applied the same way as controller workloads.
- **Fleet models:** controller `getChanges` `models` plus `GET models` (uuid + name). Fog status `modelStatus` lists local and managed models with `source`; local items omit `uuid`. `activeModels` is the managed fleet count. Registry sync reads `type`, `ca`, and `insecure`.
- **Fleet RuntimeClass:** controller `getChanges` `runtimeClasses` plus `GET runtimeClasses` (`name` + `handler`). While provisioned, a managed class wins that name. Apply only when `containerEngine` is `edgelet`; docker and podman keep the desired list without applying.
- **Status surfaces:** fog `PUT status` and `GET /v1/system/status` include applied `runtimeClasses` (`name`, `handler`, `source`) and `availableCdiDevices` (fully-qualified names; empty on docker/podman/desktop). Microservice status includes `podId` when known (edgelet = pause/sandbox; docker/podman = `containerId`).
- **Catalog-only updates:** `getChanges` `microserviceModels` reuses `GET microservices` (one GET when `microserviceList` is also true). Item add/remove with the same bind path stays in-place; a not-Ready add keeps the running projection until Ready.

### Changed

- **Local registries:** next allocated id is after the three built-in rows (was after `docker.io` and `from_cache` only).
- **Host inventory:** Edgelet no longer posts hardware or USB inventory. `deviceScanFrequency` is removed from YAML, CLI, and config GET/PATCH. Edge Guard host fingerprint is unchanged.
- **Image pull TLS:** the edgelet engine applies registry `ca` (additional trust) and `insecure` (`http://` and skip TLS verify) on container image pull. Docker and Podman still use daemon credentials only.
- **Scheduled prune:** `pruningFrequency`, disk-threshold ticks, `edgelet model prune`, and controller `getChanges.prune` delete unused unbound local models (and dangling images on the prune flag). Unbound managed models stay. `edgelet system prune` still does not prune models.
- **Watchdog:** when `watchdogEnabled` is on, Edgelet deletes all local models and refuses local `kind: Model` apply.
- **Security / vulncheck:** bump `google.golang.org/grpc` to **v1.83.2** (**GO-2026-6443** — server panic on requests missing both `:authority` and `Host`); `make vulncheck` passes with zero documented exceptions ([SECURITY.md](SECURITY.md)).
- **Go dependencies:** patch/minor bumps — `github.com/moby/moby/client` **v0.6.0** (`github.com/moby/moby/api` **v1.56.0**), `github.com/shirou/gopsutil/v4` **v4.26.8**, `github.com/sirupsen/logrus` **v1.10.2**, `modernc.org/sqlite` **v1.58.0** (Dependabot; no edgelet API changes required).

### Fixed

- **Catalog projection:** reconcile no longer rewrites the per-microservice model bind when names and generations are unchanged; name symlinks are reused; the previous version directory is kept across a `..data` swing so in-container lookups stay valid.
- **`edgelet ms inspect`:** default output is the full inspect JSON again (`raw.engineInspect` included). `--summary` remains the short card.
- **Local recreate:** removing a previous container treats “already removing” / not found as success, and local deploy no longer publishes `starting` before that remove finishes.
- **Local `ms rm`:** reconcile no longer re-inserts a `deleted` tombstone after the SQLite row is removed; `ms ls` omits gone local rows; apply of the same name allocates a new UUID.

## [1.0.3-rc.2] - September 2026

### Changed

- **Security / vulncheck:** bump `golang.org/x/crypto` to **v0.56.0** (**GO-2026-6354**, **GO-2026-6355** — SSH channel deadlock DoS on `ssh.Dial` in proxy tunnel); bump `golang.org/x/mod` to **v0.40.0** (indirect, sumdb verification fixes **GO-2026-6179** / **GO-2026-6180**); `make vulncheck` passes with zero documented exceptions ([SECURITY.md](SECURITY.md)).
- **Go dependencies:** patch/minor bumps — `github.com/miekg/dns` **v1.1.73**, `github.com/sirupsen/logrus` **v1.10.1**, `google.golang.org/grpc` **v1.83.1**, `modernc.org/sqlite` **v1.57.0** (Dependabot; no edgelet API changes required).

## [1.0.3-rc.1] - August 2026

### Changed

- **Toolchain:** Go **1.26.6** in `go.mod`, CI workflows, Dockerfiles, and quality scripts.
- **Security / vulncheck:** stdlib fixes for **GO-2026-5026**, **GO-2026-5972**, **GO-2026-6089**, **GO-2026-6090**, and **GO-2026-6218** (`net/url`, `crypto/tls`, `net/http`, `encoding/asn1`); bump `github.com/cilium/ebpf` to **v0.22.0** (**GO-2026-6238**, BTF parsing on linux cgroup setup); `make vulncheck` passes with zero documented exceptions ([SECURITY.md](SECURITY.md)).
- **Go dependencies:** minor bumps — `klauspost/compress` 1.19.2, `gopsutil/v4` 4.26.7, `google.golang.org/grpc` 1.83.0, `modernc.org/sqlite` 1.56.0.

## [1.0.2] - July 2026

### Added

- **Controller structured errors:** Field Agent parses top-level `error`, `code`, `message`, and `retryable` from Controller agent routes (`/api/v3/agent/*`) and readiness `/status` responses.
- **Status auth deprovision gate:** `PostStatusHelper` defers auto-deprovision until **5 consecutive** status auth failures over at least **60 seconds**; streak resets on successful status POST or `Provision()`.
- **OTA / provision suppress:** status-auth deprovision is suppressed while OTA reprovision is pending or `Provision()` is in flight.
- **Containerd operator docs:** [container-engine.md](docs/edgelet/container-engine.md) documents embedded containerd `config.d` drop-ins, CDI devices (GPU/accelerators), and optional `config.toml.tmpl`; manifest reference and example updated for `cdiDevices`.

### Changed

- **Controller ping readiness:** `GET /api/v3/status` **503** means not ready (no certificate-style `verificationFailed`); **200** means connected. Pair with Controller **≥ v3.8.2** for full readiness and structured agent errors.
- **Status 503 / retryable errors:** never trigger auto-deprovision; legacy `{name, message}` 401 bodies use the same streak gate as structured auth failures.
- **Embedded containerd:** k3s fork **v2.2.3-k3s1 → v2.3.2-k3s2** (`containerd/api v1.11.1`, `k8s.io/cri-api v1.36.2-k3s2`); embed pin scripts updated (`check-containerd-fork.sh`, `version.sh`).
- **Containerd config v4:** generated `config.toml` uses **version 4** with `io.containerd.server.v1.grpc` / `io.containerd.server.v1.ttrpc` plugin blocks instead of legacy top-level `[grpc]`.
- **OTA install script (linux, `containerEngine: edgelet`):** `install.sh --upgrade` and `--rollback` stop/start `edgelet-containerd` only when the new binary’s embed hash differs from `data/current`; thin-only OTAs restart `edgelet` only. Fixes upgrade abort when invoked from `/usr/share/edgelet/install.sh`.
- **Encrypted OCI deps:** pin `github.com/containers/ocicrypt v1.3.2` and `github.com/containerd/imgcrypt/v2 v2.0.3` (ProtonMail `go-crypto/openpgp`).
- **Security / vulncheck:** remove **GO-2026-5932** exception; `make vulncheck` passes with zero documented exceptions ([SECURITY.md](SECURITY.md)).

### Fixed

- **First-hit status 401 deprovision:** transient auth or readiness failures during controller restart or OTA no longer immediately call `Deprovision(true)` and wipe local state (including controller-host volume mounts).
- **Microservice memory limit units:** controller sync and local deploy YAML `memoryLimit` values are interpreted as **MiB** (Pot/ioFog wire format) and converted to bytes before cgroup enforcement on all engines (`edgelet`, `docker`, `podman`). Fixes containers failing to start with crun errors such as “memory limit could be too low” when limits like `1024` were intended as 1 GiB.
- **ControlPlane register state on deprovision:** deprovision clears `system_control_plane.controller_registered` and `initial_rebuild_skipped` in SQLite (not only in-memory state), so reprovision re-registers the local controller microservice with Pot after an accidental deprovision.
- **Embedded containerd socket:** register containerd 2.3 server plugins (`grpc`, `ttrpc`, `metrics`, `debug`) so `/run/edgelet/containerd.sock` is created; fixes `edgelet-containerd` crash loop / health-check timeout after the 2.3 bump.
- **CRI env mapping:** `KeyValue.Value` is `[]byte` in cri-api v1.36.2-k3s2 (embedded engine build/runtime fix).
- **Interactive exec TERM:** TTY exec sessions inject `TERM=xterm-256color` when the container has none, on edgelet and docker/podman engines; controller exec default shell aligned with local interactive exec (no bare `clear` preamble).

## [1.0.1] - July 2026

### Added

- **Volume reference docs:** operator guide for CONFIGMAP/SECRET mounts, host paths, and persistence in `docs/edgelet/volumes.md`.
- **EdgeletAPI OpenAPI:** `GET /v1/controlplane/apply/{operationId}` documents `ControlPlaneApplyOperationResponse` with running, succeeded, and failed examples.

### Changed

- **Pot config key names:** local YAML and controller wire keys aligned with Pot `agent-service.js` — `diskLimit`, `logLimit`, `logDirectory`, `memoryLimit`, `cpuLimit` (CLI short codes `d`, `l`, `ld`, `m`, `p` unchanged). Legacy YAML aliases `logDiskDirectory` and `logDiskLimit` remain readable on load.
- **Controller config sync:** `GET config` applies only keys whose values differ from the in-memory config, avoiding unnecessary rewrites and validation on unchanged fields.
- **Disk limit ceiling:** maximum `diskLimit` and `logLimit` raised to **100 TB** (was 100 GB).
- **Image load (embedded engine):** `edgelet image load -f` accepts gzip-compressed `.tar.gz` archives as well as plain `.tar` on `containerEngine: edgelet`, matching `docker load` / `podman load` behavior (`docker` / `podman` engines unchanged).
- **Image remove selectors:** `edgelet image rm` resolves repository:tag (including short names such as `alpine:3.19`), full or short image IDs from `image ls`, and unique image ID prefixes (minimum 3 hex characters), with ambiguous prefix errors listing candidates.
- **Toolchain:** Go **1.26.5** in `go.mod`, CI workflows, Dockerfiles, and quality scripts.
- **Go dependencies:** minor bumps — `klauspost/compress` 1.19.0, `gopsutil/v4` 4.26.6, `golang.org/x/sys` 0.47.0, `golang.org/x/term` 0.45.0.

### Fixed

- **Controller config key mismatch:** Pot `GET config` snapshots no longer fail to map or spuriously reload when wire keys used legacy names (`diskConsumptionLimit`, `logDiskDirectory`, etc.) that did not match Edgelet's config model.
- **Embed bundle extract:** idempotent when hash dir exists; fixes `edgelet-containerd` crash loop on restart (`rename extracted bundle: file exists`).
- **Embed bundle aux readiness:** pin legacy `iptables` aux symlink after `EnsureExtracted`; log bundle readiness failures.
- **Data-plane shutdown:** remove `EnsureExtracted` from runtime-bootstrap SIGTERM shutdown path.
- **Data-plane recovery docs:** operator troubleshooting ladder; systemd `StartLimit` and openrc respawn guard on `edgelet-containerd`.
- **Coordinated MS drain** before data-plane stop on runtime split (`edgelet runtime drain`).
- **Catalog-agnostic shim/child teardown** with aligned 120s stop budget.
- **EBUSY-safe stale task cleanup** on data-plane bootstrap.
- **Data-plane orphan reap** (`edgelet runtime reap-orphans`) and operator recovery docs.
- **Containerd watchdog during data-plane drain:** control plane no longer self-restarts when the CRI socket is intentionally down during coordinated `edgelet-containerd` stop.
- **Control-plane resume after data-plane restart:** CRI usability probe before clearing quiesce; bootstrap drain CLI retries API/socket for 45s; `engine_ready_resume` wakes reconcile when `edgelet-containerd` returns.
- **Bootstrap drain outcome:** retry nested `edgelet runtime drain` on unix `EOF` after long drains; align CLI HTTP timeout with `--timeout` so server drain can exceed 60s.
- **Data-plane drain teardown:** removes drained workload containers so catalog runtimes recreate cleanly after restart.
- **Stale task cleanup:** recurse into `k8s.io` namespace dirs instead of deleting the namespace root.

### Known limitations

- ~~**govulncheck exception (embedded engine):** **GO-2026-5932** documents transitive `golang.org/x/crypto/openpgp` from containerd encrypted-image support (`ocicrypt` / `imgcrypt`); no upstream fix version.~~ Resolved in **1.0.2** (`ocicrypt v1.3.2` / `imgcrypt v2.0.3` pins).

## [1.0.0] - July 2026

### Added

- **Microservice control WebSocket signals:** when controller `microserviceConfig` changes, Edgelet pushes opcode `0xC` on `/v1/microservices/control` so workloads can fetch `GET /v1/microservices/config`. Agent hot reload pushes opcode `0xF` for resource-limit changes.
- **`edgelet system status` resource breakdown:** `agentCpuPercent`, `agentMemoryMiB`, optional embedded `runtime*` fields, and `edgeletTotal*` stack totals on `GET /v1/system/status`.

### Fixed

- **Agent log WebSocket idle disconnect:** quiet `follow=true` streams no longer drop at ~60s with `i/o timeout` and Controller close code 1006. Agent log sockets now use exec-parity WS ping/pong keepalive, a 120s pending read deadline aligned with Controller `logPendingTimeoutMs`, and no read deadline while actively streaming. Intentional session stop sends WebSocket close **1000** with reason `session stopped`. Pair with Controller WS ping on agent log/exec sockets.
- **Agent exec WebSocket idle policy:** exec agent sockets now match log keepalive (120s pending, no read deadline while active, graceful **1000** on intentional stop). Controller exec shell sessions use a **24-hour** agent-side max duration (was 30 minutes).

### Changed

- **Controller log/exec session cap:** agent log streaming stops after **24 hours** with close reason `max session duration` (edge safety cap; Controller session TTL may apply sooner).

- **Agent resource metrics:** `cpuUsage` / `memoryUsage` now report edgelet stack totals using process RSS and smoothed CPU (control plane + embedded containerd child when present). Controller `PUT status` keys are unchanged; reported values are more accurate (especially memory). External `docker` / `podman` engines remain agent-only totals.

## [1.0.0-rc.6] — June 2026

Release candidate introducing multi-session exec (Controller Plan 17 parity), local concurrent `edgelet ms exec`, and control-plane restart. Pair with Controller **v3.8.x** including Plan 17 multi-exec sessions.

### Added

- **Multi-exec session model:** field agent polls `GET /api/v3/agent/exec/sessions` and attaches per `sessionId` over session-scoped agent WebSocket; MessagePack `execId` equals `sessionId`.
- **Local concurrent exec:** unlimited concurrent `edgelet ms exec` sessions per microservice with owner-safe runtime ids and attach teardown.
- **Exec start gate:** `POST /v1/ms/{id}/exec/sessions` blocks up to 15s; timeout returns **`EXEC_START_TIMEOUT`** (CLI maps to a retry hint).
- **Status `execSessionIds[]`:** reports local controller attachment session ids per microservice (not local CLI sessions).
- **ControlPlane restart:** `edgelet controlplane restart [--pull]` and `POST /v1/system/controlplane/restart` bounce the local controller container while provisioned; preserves UUID and volumes.
- **Race detector Make targets:** `make test-race` (full unit-test tree on host), `make test-linux-race` (+ `-arm64` / `-amd64` for Linux Docker parity with CI tag matrix).

### Changed

- **Removed legacy agent exec WebSocket path** (`WS /agent/exec/{microserviceUuid}`) and init MessagePack pairing; exec is no longer gated on `execEnabled`.
- **ProcessManager exec registry:** owner-aware sessions on all engines; `StopExecSession` waits before delete with orphan sweep.

### Fixed

- **Local vs controller exec collision:** deterministic `{containerID}-exec` id removed; local and controller sessions no longer cross-kill.
- **Dead attach after POST 200:** sync start gate prevents returning a session id before the shell is ready.
- **Network manager boot retry:** no longer recurses on missing IPv4 at boot; degraded continue with background retry.
- **Embedded containerd stale tasks:** orphaned runtime task dirs cleaned on data-plane bootstrap without wiping image cache.
- **Controller reconnect reconcile:** field agent live-reconciles from Pot on reconnect; deduplicated init reload vs getChanges.

## [1.0.0-rc.4] — June 2026

Release candidate fixing controller exec/log WebSocket pairing after failed or timed-out sessions, and decoupling local API startup from Pot controller reachability. Pair with Controller **v3.8** (exec teardown raises `execSessions: true` on all disable paths).

### Changed

- **Exec WebSocket lifecycle:** each new exec session calls `Reset()` then a fresh dial to `GET /api/v3/agent/exec/{microserviceUuid}`; stale `Pending`/`Active` handler state no longer skips `Connect()`.
- **Log WebSocket lifecycle:** same reset-and-reconnect hygiene for log session handlers (`Reset()` before `Connect()` on session start; `Disconnect()` fully clears state).
- **Exec session reconcile:** `HandleExecSessions` treats a finished shell (`GetExecSessionStatus` → `false`) as not running; recreates exec when the process is gone or the controller WebSocket is disconnected.
- **Boot controller sync:** provisioned startup loads registries, volume mounts, and microservices from SQLite first via async `bootstrapControllerSync()`; live Pot refresh runs after ping succeeds without blocking supervisor startup.
- **Supervisor startup order:** Edgelet API starts after container engine and process-manager wire so `edgelet ms ls` and local status work before optional modules finish; `OnProcessManagerReady()` notifies PM when cache bootstrap completes before PM exists.
- **`IsControllerConnected`:** live paths use cached reachability from ping workers only (no inline controller ping from worker or sync code); cache reads (`fromFile=true`) unchanged.
- **JWT vs controller status:** valid credentials at boot set `NOT_CONNECTED` / `controllerVerified=false` until a successful ping; JWT success alone no longer implies Pot is reachable.
- **`/health/ready`:** ready when the local API is listening and daemon status is RUNNING or WARNING; not gated on provisioned state or controller connectivity.
- **CLI startup errors:** distinguish `LOCAL_API_STARTING` (daemon up, API not ready), `DAEMON_UNAVAILABLE` (no daemon), and `CONTROLLER_OFFLINE` (local API up, Pot unreachable); replaces the generic “still initializing” message for connection-refused cases.
- **Offline volume mounts at boot:** cache bootstrap skips live `loadVolumeMounts()` when the controller is unreachable; uses SQLite-backed volume-mount state instead.

### Fixed

- **Controller TLS for log/exec WebSocket sessions:** WSS dials load `controllerCert` from file paths (same as HTTPS), fixing `failed to decode PEM block` and `certificate signed by unknown authority` when `controllerCert` points at a PEM file.
- **`secureMode` config parsing:** values `false`, `0`, and `no` (including from `edgelet config --sec off`) now correctly disable secure mode instead of being treated as enabled.
- **Stale exec WebSocket after failed pairing:** after user timeout or controller cleanup, retrying exec without restarting edgelet no longer logs “skipping Connect (state=3)” while the controller sees no agent upgrade.
- **`Disconnect()` state leak:** exec and log handlers force `Disconnected` on teardown instead of leaving `Pending`/`Active` in memory (cached per-UUID handler map).
- **Orphan exec cleanup:** `execEnabled=false` always stops local exec and resets the WebSocket handler, even when session maps are empty.
- **Cancelled context on reconnect:** handler `ctx` is recreated on `Reset()` so ping/read workers survive a second connect.
- **Slow CLI after restart with Pot down:** `edgelet system info` and `edgelet ms ls` no longer wait on multi-minute sync controller I/O (ping, fog config, live volume mounts) before the local unix socket accepts connections.
- **Misleading “API still initializing”:** connection refused on `/run/edgelet/edgelet.sock` while the daemon process exists now reports local API startup (`LOCAL_API_STARTING`) instead of implying controller sync is in progress.
- **False controller-up at boot:** JWT initialization no longer sets `ControllerStatusOK` before the first successful ping, avoiding live Pot fetches during unreachable-controller startup.

### Known limitations (rc)

- **Pre-release:** `v1.0.0-rc.3` is a release candidate, not production GA.
- **Re-init on live socket:** controller supports init-frame reuse on an open agent socket; edgelet defaults to a fresh dial per new `execId` (optional optimization deferred).
- **Controller sync SLA:** local API target ≤15s with containerd up and Pot down; full microservice reconcile after Pot returns remains best-effort (no hard SLA).
- **Boot vs getChanges init:** SQLite-first bootstrap runs in parallel with the existing `initialization` / `config/changes` handshake; duplicate reconcile when Pot comes back may occur (follow-up).
- **Runtime restart order (split):** manual `systemctl restart edgelet && restart edgelet-containerd` can race attach; restart `edgelet-containerd` first, then `edgelet`.
- **Follow-up (not in this rc):** network manager unbounded retry on total IPv4 failure; automated stale containerd shim/task-dir cleanup; Pot REST / getChanges semantics unchanged.

## [1.0.0-rc.1] — mid-June 2026

Release candidate after provision lifecycle hardening, runtime observability fixes, and supply-chain follow-up. Pair with Controller **v3.8.0-beta.1** or newer v3.8 line.

### Added

- **Lifecycle dev gates:** `make pre-it` (vet + lint + lifecycle unit tests); optional `make test-lifecycle-race` and `make test-deadlock` for concurrency audits.
- **Deadlock audit doc:** operator-facing lock inventory and fixes in `docs/edgelet/deadlock-audit.md`.
- **Healthcheck shell helper:** shared `ShellCommandForScript` (bash → sh → busybox) for `CMD-SHELL` healthchecks and default exec sessions on minimal images.

### Changed

- **Live reprovision:** `edgelet system provision` on a running daemon reloads registries, volume mounts, microservices, and config without restarting background workers.
- **Split log basenames:** `edgelet.service` writes `edgelet.*.log`; `edgelet-containerd.service` writes `edgelet-containerd.*.log` under the same `logDirectory` (60/40 rotation budget when runtime split is enabled). See `docs/edgelet/logging.md`.
- **Disk usage metric:** `edgelet system status` `diskUsage` walks the full configured `diskDirectory` instead of legacy `messages/archive` + `volumes/` partial sums; automatic archive prune removed (greenfield).
- **Image drift (embedded engine):** reconcile compares images with `imageref.Match` so controller short names (e.g. `user/repo:tag`) match runtime `docker.io/` prefixes without endless `config_drift` UPDATE loops.
- **Deprovision cleanup:** volume-mount index cleanup no longer holds locks across slow filesystem work that blocked the process-manager monitor during background deprovision.
- **Changes worker resilience:** panic recovery and per-cycle timeout so `config/changes` polling continues at `changeFrequency` after handler failures.
- **Go dependencies:** minor bumps — `containerd/typeurl/v2` 2.3.0, `fsnotify` 1.10.1, `docker/go-connections` 0.7.0, `golang.org/x/crypto` 0.53.0, `pflag` 1.0.10.
- **Supply-chain CI:** SHA-pinned GitHub Actions bumps (checkout v6, docker setup-buildx/qemu v4, action-gh-release v3, cosign-installer 4.1.2) across ci, release, codeql, govulncheck, and scorecard workflows.
- **CI lint:** `quality-linux.sh` runs vet plus a single full golangci pass; CI lint job aligned (no redundant staticcheck chain).

### Fixed

- **Volume mount deadlock:** CONFIGMAP/SECRET version bumps during `config/changes` no longer re-acquire `indexLock` and freeze the changes worker.
- **Live reprovision gap:** reprovision without daemon restart now loads controller microservices (same path as cold `Start()`).
- **Deprovision monitor stall:** process-manager container monitoring continues through deprovision volume cleanup.
- **False-positive image drift:** embedded-engine reconcile no longer recreates microservices when only the Docker Hub hostname prefix differs.
- **Misleading disk metric:** status `diskUsage` now reflects deployed workload data under `/var/lib/edgelet/` when volumes and MS data are present.
- **Log file confusion:** control-plane traffic lands in `edgelet.0.log` instead of being rotated into secondary files while `edgelet-containerd` bootstrap stays in its own series.
- **`CMD-SHELL` healthchecks:** succeed on images with bash but no `/bin/sh` when bash is present.

### Known limitations (rc)

- **Pre-release:** `v1.0.0-rc.1` is a release candidate, not production GA.
- **Host-network DNS:** `edgelet.default.svc.bridge.local` injection remains an accepted limitation for host-network microservices.
- **Provisioned guard IT:** blocked `ms rm` / `controlplane delete` when provisioned still deferred (requires live system fog).

## [1.0.0-beta.3] — mid-June 2026

Production hardening release paired with Controller **v3.8.0-beta.1**. Deploy Edgelet and Controller v3.8 together; greenfield ControlPlane YAML only.

### Added

- **Controller microservice register-once:** after provision and local ControlPlane deploy, Edgelet calls `POST /api/v3/agent/controller/register` once and retries until success; no re-register on spec drift.
- **OTA controller semver:** `GET /api/v3/agent/version` `semver` field normalized to `vX.Y.Z` for `install.sh`; `provisionKey` and `expirationTime` (Unix ms) drive post-OTA reprovision (private key rotation only; stable `iofogUuid`).
- **Per-OS install paths:** documented linux, darwin, and windows directory tables in README and `docs/edgelet/installation.md`; embedded `uninstall.sh` in the install monolith; linux `/usr/share/edgelet/` ships both scripts after curl-only install.

### Changed

- **ControlPlane manifest v3.8:** OIDC auth, EdgeOps Console, TLS, and `controller.publicUrl` / `trustProxy`; canonical env projection (`AUTH_*`, `OIDC_*`, `CONSOLE_*`, `TLS_*`, `INTERMEDIATE_CERT`); host ports **51121** (API) and **80** → console.
- **Config hot-reload:** PATCH `/v1/config` and `edgelet system reload` apply log level without service restart; shared reload path for SIGHUP, PATCH, and POST reload; `logging.InstanceConfigUpdated` on hot reload.
- **Moby SDK (docker/podman engine):** replaced legacy `github.com/docker/docker` with `github.com/moby/moby/client@v0.4.1` and `github.com/moby/moby/api@v1.54.2`; removed govulncheck exceptions **GO-2026-4887** / **GO-2026-4883**.
- **`edgelet system reload` UX:** human success output (spinner model) when not using structured `-o`.

### Fixed

- **Curl-only linux install:** `/usr/share/edgelet/uninstall.sh` now present after pipe-to-bash install (embedded in assemble pipeline).
- **macOS install:** darwin uses `/var/run/edgelet` (not `/run`) and `/usr/local/share/edgelet/` for bundled scripts; avoids failures on default macOS layout.

### Breaking

- **Legacy ControlPlane YAML rejected:** keys such as `auth.url`, `ecnViewer*`, `spec.https`, Keycloak/viewer/ssl-era fields fail validation; use v3.8 schema and examples under `docs/edgelet/examples/controlplane.yaml`.

### Known limitations (beta)

- **Pre-release:** `v1.0.0-beta.3` is not production GA; pair with Controller **3.8.0-beta.1** or newer v3.8 line.
- **Provisioned guard IT:** blocked `ms rm` / `controlplane delete` when provisioned deferred (requires live system fog); unprovisioned lifecycle covered in CP IT.

## [1.0.0-beta.2] — mid-June 2026

### Fixed

- **Cgroup preflight on LXC/VM machine roots:** OpenRC hosts with `/.lxc` cgroup layout (e.g. OrbStack Alpine) no longer fail cold boot with a misleading docker `--privileged` error. Machine-root paths are distinguished from workload-nested containers; `edgelet cgroup-preflight` performs light mount/mode checks only; strict delegation validation runs after bootstrap prep.
- **LXC/VM machine OpenRC containerd restart:** `/.lxc/init` staging cgroups are treated as machine-root boundaries (not workload-nested). Runtime bootstrap skips Moby-style reparent when `edgelet-cgroup-prep` already delegated at the unified root and `/.lxc`, then prepares the OpenRC/service staging cgroup and `/edgelet` before spawning embedded containerd (OrbStack Alpine cold boot).
- **OpenRC sysinit prep:** `edgelet-cgroup-prep` reparents unified root and `/.lxc` cgroups and delegates `cpu`/`memory`/`pids` before `edgelet-containerd` starts (Moby/dind-style).

### Changed

- **`cgroupNested` status:** `true` only for workload containers (Docker/k8s dev deploy), not LXC/VM machine boundaries.

## [1.0.0-beta.1] — mid-June 2026
Hotfix pre-release after `v1.0.0-beta.0`. GitHub Releases remain binary-only; `install.sh` is now self-contained.
### Fixed
- **Curl / fresh-host install:** `install.sh` no longer requires co-located `scripts/lib/` or `packaging/init/` on the release download path. A single `install.sh` from GitHub Releases embeds init helpers and unit templates (assemble pipeline); fixes `Missing init helper scripts` on first install.
- **Post-install layout:** `/usr/share/edgelet/` ships self-contained `install.sh` / `uninstall.sh` and config samples only — not `lib/` or `init/` trees.
### Changed
- **Supply-chain CI:** Dependabot (gomod + github-actions), CodeQL for Go, pinned Actions and Docker base images, `read-all` workflow defaults, keyless cosign signatures on release assets, bounded fuzz smoke in CI, `SCORECARD_TOKEN` for OpenSSF Scorecard branch-protection checks.
- **Dependencies:** `golang.org/x/net` bumped (vulnerability reduction).
### Known limitations (beta)
- **Pre-release:** `v1.0.0-beta.1` is not production GA; expect refinements before 1.0.0.

## [1.0.0-beta.0] — mid-June 2026

First public pre-release of **Edgelet** — a greenfield edge runtime and ioFog/PoT node agent (`github.com/eclipse-iofog/edgelet`). GitHub Releases are marked **Pre-release** and ship binary-only artifacts (no DEB/RPM, no release tarballs).

### Added

- **Single `edgelet` binary** per platform: Linux thin wrapper (~31 MiB download) with k3s-style zstd embed and lazy extract to `/var/lib/edgelet/data/current/`; macOS and Windows monolithic builds for external Docker/Podman only.
- **Embedded Linux runtime** (`containerEngine: edgelet`, default on Linux): in-process containerd (k3s fork), CRI socket at `/run/edgelet/containerd.sock`, static `crun` 1.28 in the embed bundle.
- **Multi-engine support on Linux:** `edgelet`, `docker`, or `podman` via config; desktop platforms support `docker` and `podman` only.
- **EdgeletAPI** on-device operator API at `https://127.0.0.1:54321` with routes under `/v1/...`, RBAC group `edgelet.iofog.org/v1`, TLS/PKI under `/etc/edgelet/`.
- **Field agent** for Controller sync; Pot REST remains at `/api/v3/...` on the controller URL (unchanged contract).
- **Operator CLI** (Cobra): grouped commands (`system`, `ms`, `image`, `registry`, `runtimeclass`, `config`, `deploy`, `provision`), structured `-o json|yaml`, shell completion, generated docs under `docs/cli/`.
- **`edgelet init-config`:** write default config from template when missing (idempotent).
- **Binary-only install/OTA:** `install.sh` / `uninstall.sh` for Linux, macOS, and Windows; `--upgrade` / `--rollback` with receipt under `/var/backups/edgelet/`; six Linux init system templates.
- **Release packaging:** `scripts/release-binaries.sh` produces seven binaries + `SHA256SUMS` + config/CA samples.
- **Seven release binaries:** `edgelet-linux-{amd64,arm64,arm,riscv64}`, `edgelet-darwin-{amd64,arm64}`, `edgelet-windows-amd64.exe`.
- **Dual publish:** Eclipse upstream at [eclipse-iofog/edgelet](https://github.com/eclipse-iofog/edgelet); Datasance mirror at [Datasance/edgelet](https://github.com/Datasance/edgelet) with identical tags (separate GHCR namespaces).
- **Container image:** `ghcr.io/eclipse-iofog/edgelet:<tag>` (scratch base, `EDGELET_DAEMON=container`); Datasance mirror: `ghcr.io/datasance/edgelet:<tag>`.
- **macOS release build path:** `test/release/build-all.sh` (Docker embed loop) for developers without native Linux cross-toolchains.
- **Arch smoke scripts:** `test/release/smoke-linux-{arm,riscv64}.sh` for post-build daemon, version, and CRI socket checks.
- **Security gates:** `make security-code` (gosec), `make vulncheck` (govulncheck), CI workflow for vulnerability scanning; see [SECURITY.md](SECURITY.md).
- **SQLite persistence** for local state, deploy manifests, and runtime metadata.
- **Local deploy manifest** uses single `spec.image` (no per-arch image maps).
- **FogType / arch mapping:** amd64, arm64, riscv64, arm (32-bit) for provision and status display.

### Changed

- **Product identity:** greenfield rebrand to Edgelet — paths under `/var/lib/edgelet`, `/etc/edgelet`, `/run/edgelet`; labels and env vars use `edgelet.iofog.org/*` and `EDGELET_*`.
- **Daemon entry:** bare `edgelet` invokes the CLI; start the daemon with `edgelet daemon` or `systemctl start edgelet`.
- **Provision payload** includes configured `containerEngine` and build metadata sent to the Controller.
- **CLI redesign (breaking vs legacy ioFog Agent CLI):** command groups and flags replaced flat `iofog-agent` verbs; see [docs/edgelet/migration-from-iofog-agent-cli.md](docs/edgelet/migration-from-iofog-agent-cli.md). Daemon unreachable returns exit code **10**.
- **Documentation:** operator docs under `docs/edgelet/` (architecture, deployment, EdgeletAPI, container engine).
- **Toolchain:** Go 1.26.x; containerd **v2.2.3-k3s1** with pinned CRI API replacements.
- **Quality tooling:** golangci-lint v2 (govet, revive, staticcheck, errcheck, formatters, misspell, errorlint); gosec run separately from lint.

### Fixed

- **Embed packaging:** single `.tar.zst` per arch in `go:embed` (prevents multi-arch artifact accumulation inflating binary size).
- **CRI lifecycle:** microservice restart and stop/start on the embedded engine use remove+create+start instead of failing with non-restartable container errors.
- **Logging on arm32:** size cap avoids int overflow on 32-bit platforms.
- **Embed cross-build on macOS:** host-arch tooling and zlib dev packages for arm/riscv64 fat-runtime link.
- **gosec and vulnerability findings** addressed across `cmd/`, `internal/`, and `pkg/`; documented exceptions only where noted in [SECURITY.md](SECURITY.md).

### Known limitations (beta)

- **Pre-release:** `v1.0.0-beta.0` is not a production GA; expect API and packaging refinements before 1.0.0.
- **Windows (Tier 2):** `edgelet-windows-amd64.exe` is built and published; there is no Windows integration-test matrix or Windows service installer in this release.
- **macOS:** supported as a **development platform** with external Docker/Podman only — not positioned as a production far-edge node OS.
- **linux/arm smoke depth:** arm32 (`edgelet-linux-arm`) builds in the release matrix; full arch smoke is validated on Linux with binfmt or native hardware. Running arm smoke under macOS Docker/QEMU may segfault after embed extract even when the binary build succeeds.
- **linux/riscv64:** release build and smoke script pass on macOS Docker; fleet validation on real riscv64 hardware is limited in beta.
- **Binary-only distribution:** no DEB/RPM packages and no release `.tar.gz` bundles; use `install.sh` or copy the raw binary.
- **OTA depth:** one previous release for thin-binary rollback; fat embed bundle keeps `current` / `previous` symlinks only.
- **Codecov:** coverage upload not wired; badge is a placeholder until post-beta CI work.
- **Dependency exceptions (docker/podman engine):** govulncheck documents two accepted findings in the pinned `github.com/docker/docker` client SDK (Moby AuthZ plugin advisories **GO-2026-4887** / **GO-2026-4883**, CVE-2026-34040). Edgelet uses the SDK as a **client** to local engines; typical edge deployments do not enable AuthZ plugins. Operators should run a patched Docker Engine (≥ 29.3.1) or equivalent Podman. Full rationale and fix timeline: [SECURITY.md](SECURITY.md).

### Binary size (linux thin download gate)

| Arch          | Thin binary | ≤ 55 MiB |
|---------------|-------------|----------|
| linux/amd64   | ~34.7 MiB   | yes      |
| linux/arm64   | ~31.7 MiB   | yes      |
| linux/riscv64 | ~32.2 MiB   | yes      |
| linux/arm     | ~31.8 MiB   | yes      |