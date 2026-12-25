## edgelet shutdown

Control-plane stop for init systems

### Synopsis

Gracefully stops the edgelet daemon. Used by the service files. Microservices keep running unless shutdownPolicy=drain-all or --drain is given.

```
edgelet shutdown [flags]
```

### Options

```
      --drain   Stop microservices cleanly before the daemon stops (embedded engine)
  -h, --help    help for shutdown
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


