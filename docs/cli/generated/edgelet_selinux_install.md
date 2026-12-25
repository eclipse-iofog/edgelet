## edgelet selinux install

Load the policy module and label the files of Edgelet

### Synopsis

Loads the policy module and labels the files of Edgelet. Run it again after a
change of diskDirectory. Images from before the policy get their label once, which
needs all microservices stopped and can take some minutes.

```
edgelet selinux install [flags]
```

### Options

```
  -h, --help   help for install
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

* [edgelet selinux](edgelet_selinux.md)	 - SELinux policy for microservices of the embedded engine


