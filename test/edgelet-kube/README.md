# edgelet-kube VM tests

Two suites run edgelet-kube in a Lima VM. GitHub CI doesn't run them.

| Suite | What it checks | Node |
| --- | --- | --- |
| `run-all.sh` | Install, node Ready, API access from the host, CoreDNS, pod placement, local storage, three restarts. All addons are on | Ubuntu |
| [`lifecycle/run-all.sh`](lifecycle/README.md) | Restart, crash, network policy, reboot, backup, upgrade and rollback, `crictl`, container security, uninstall. All addons are off | Ubuntu, Alpine, AlmaLinux |

```bash
./test/edgelet-kube/run-all.sh
./test/edgelet-kube/lifecycle/run-all.sh --skip-build
```

`run-all.sh` stops when the node doesn't become Ready. After that, a failed check doesn't stop the next ones, and the end of the output lists what failed.

Each suite uses a VM of its own, because the lifecycle suite deletes the cluster. `vm-stop.sh --vm-name=NAME --delete` removes a VM.
