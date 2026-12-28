# Image pull failure

Checks for an image that can't be downloaded.

| Case | What it checks |
|------|----------------|
| Nothing running yet | `edgelet deploy` of a missing image leaves the microservice **queued**. `imagePullStatus` is `failed`, and the status shows the download error. There is no container, and `restartCount` stays 0. |
| Controller already running | The running container stays when the new Controller image is missing, also after the next try. The status stays **running** and shows the failed download. |

`inside.sh` runs on the node and works with every engine. Two suites use it:

```bash
# Docker engine, on the engine-lifecycle VM. Installs Edgelet again and removes its data there.
./test/image-pull-failure/run-all.sh
./test/image-pull-failure/run-all.sh --skip-setup --skip-build --skip-start

# Embedded engine
./test/embedded/vm-test.sh --case=image-pull
```

The first case needs a registry that answers, and the second one downloads a Controller image. Host ports 80 and 51121 must be free.
