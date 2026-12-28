# Engine change tests

Change `containerEngine` on a running node, between the embedded engine and Docker. The tests run in a Lima VM that has Docker.

```bash
# Build, VM, install and both directions
./test/engine-lifecycle/run-all.sh

# One direction
./test/engine-lifecycle/run-all.sh --switch=edgelet-to-docker
./test/engine-lifecycle/run-all.sh --switch=docker-to-edgelet

# The VM is running and the binary is built
./test/engine-lifecycle/run-all.sh --skip-setup --skip-build --skip-start
```

## What each direction checks

1. A clean install with `install.sh` and the first engine. The microservice runs there.
2. After `edgelet config --container-engine`, Edgelet reports `runtime.pendingRestart: true` and removes the container.
3. After a restart of `edgelet`, the microservice runs on the new engine, and only there.
4. Docker beside Edgelet: `docker run` works, also after a restart of containerd and Docker, and the microservice still runs.

## Files

| File | Purpose |
|------|---------|
| `run-all.sh` | Setup, build, VM and both directions |
| `engine-switch-test.sh` | The checks for one direction |
| `vm-install.sh` | Clean install with `install.sh`. Removes the Edgelet on the VM and its data |
| `vm-start.sh`, `vm-stop.sh` | Lima VM `edgelet-engine-lifecycle` |
| `setup.sh`, `build.sh` | The scripts of `test/embedded/` |
| `lima-ubuntu-docker.yaml` | Ubuntu 24.04 with Docker. The containerd of the host stays on, because Docker uses it |

## Related suites

The suites `image-pull-failure`, `workload-continuity` and `control-plane` use the same VM. `workload-continuity` restarts Edgelet with the Docker engine. `test/embedded/engine-switch-container.sh` changes the engine of Edgelet in a container.
