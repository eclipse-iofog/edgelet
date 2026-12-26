package bundle

import "strings"

// clientValueFlags are the global flags of ctr and crictl that take a value.
var clientValueFlags = map[string]bool{
	DataDirFlag: true,

	// ctr
	"address": true, "a": true,
	"connect-timeout": true,
	"namespace":       true, "n": true,

	// ctr and crictl
	"timeout": true, "t": true,

	// crictl
	"config": true, "c": true,
	"image-endpoint": true, "i": true,
	"max-retries":      true,
	"profile-cpu":      true,
	"profile-mem":      true,
	"runtime-endpoint": true, "r": true,
	"tracing-endpoint":                  true,
	"tracing-sampling-rate-per-million": true,
}

// GlobalArgs splits the arguments of a client, without its name, into the part
// that can hold flags of edgelet-kube and the rest. The rest can hold a command
// that runs in a container, and its flags can have the same names. For ctr and
// crictl it starts at their subcommand, for kubectl at "--".
func GlobalArgs(client string, args []string) (global, rest []string) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return args[:i], args[i:]
		}
		if client == "kubectl" {
			continue
		}
		if !strings.HasPrefix(arg, "-") {
			return args[:i], args[i:]
		}
		if clientValueFlags[strings.TrimLeft(arg, "-")] {
			i++
		}
	}
	return args, nil
}
