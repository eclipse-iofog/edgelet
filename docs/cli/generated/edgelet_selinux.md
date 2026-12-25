## edgelet selinux

SELinux policy for microservices of the embedded engine

### Synopsis

Manages the SELinux policy that separates microservices from the host and
from each other. It needs the package container-selinux of the distribution.

Order on a node that already runs microservices: edgelet shutdown --drain, stop the
service, edgelet selinux install, set selinux: "on" in config.yaml, start the service.
Bind mounts from the host need a container label that you set yourself.

### Options

```
  -h, --help   help for selinux
```

### Options inherited from parent commands

```
      --debug            Debug logging
      --no-color         Disable color and interactive UX
  -o, --output string    Output format: human, json, yaml (default "human")
      --quiet            Suppress interactive progress output
      --socket string    Edgelet API unix socket path
      --timeout string   Request timeout
      --verbose          Verbose logging
```

### SEE ALSO

* [edgelet](edgelet.md)	 - Local CLI for the Edgelet daemon
* [edgelet selinux install](edgelet_selinux_install.md)	 - Load the policy module and label the files of Edgelet
* [edgelet selinux remove](edgelet_selinux_remove.md)	 - Unload the policy module
* [edgelet selinux status](edgelet_selinux_status.md)	 - Show the state of SELinux and of the policy module


