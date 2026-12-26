// Package containerd runs containerd as a child of the fat runtime.
// crun is the CRI runtime, and SystemdCgroup follows the cgroup driver.
package containerd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/eclipse-iofog/edgelet-kube/internal/bundle"
	"github.com/eclipse-iofog/edgelet-kube/internal/paths"
)

const (
	// ChildArg is the re-exec switch for the process that serves containerd.
	ChildArg = "--edgelet-kube-containerd-child"

	// SocketEnv is the containerd socket for ctr and crictl when the command
	// line does not name one.
	SocketEnv = "EDGELET_KUBE_CONTAINERD_SOCKET"
)

// installedSocket is the containerd socket ctr and crictl use when the
// command line and SocketEnv are empty.
var installedSocket = paths.ContainerdSocket

// WantsClient reports whether args invoke ctr or crictl with a client command.
// A data-dir flag on its own leaves the process on the recognition path.
// Without any argument, the client prints its help.
func WantsClient(name string, args []string) bool {
	if name != "ctr" && name != "crictl" {
		return false
	}
	return len(args) == 1 || hasClientArgs(args)
}

func hasClientArgs(args []string) bool {
	flag := "--" + bundle.DataDirFlag
	for i := 1; i < len(args); i++ {
		switch {
		case args[i] == flag:
			i++
		case strings.HasPrefix(args[i], flag+"="):
		default:
			return true
		}
	}
	return false
}

// clientSockets resolves the runtime and image sockets and the arguments left
// for the client. An image socket differs only when a flag names one.
func clientSockets(client string, args []string) (runtime, image string, rest []string, err error) {
	runtime, image, rest, err = splitClientArgs(client, args)
	if err != nil {
		return "", "", nil, err
	}
	if runtime == "" {
		runtime = os.Getenv(SocketEnv)
	}
	if runtime == "" {
		runtime = installedSocket
	}
	if image == "" {
		image = runtime
	}
	runtime, image = socketPath(runtime), socketPath(image)
	for _, socket := range []string{runtime, image} {
		if socket == "" {
			return "", "", nil, errors.New("containerd socket is required")
		}
		if err := checkSocket(socket); err != nil {
			return "", "", nil, err
		}
	}
	return runtime, image, rest, nil
}

// splitClientArgs takes the socket flags and our data-dir flag out of args. It
// leaves the client's subcommand and what follows it alone.
func splitClientArgs(client string, args []string) (runtime, image string, rest []string, err error) {
	global, command := bundle.GlobalArgs(client, args)
	for i := 0; i < len(global); i++ {
		flag, value, hasValue := strings.Cut(global[i], "=")
		var target *string
		// ctr and crictl take a flag with one or two dashes.
		switch name := strings.TrimPrefix(strings.TrimPrefix(flag, "-"), "-"); {
		case flag == "--"+bundle.DataDirFlag:
			target = new(string)
		case name == "address" || name == "a" || name == "runtime-endpoint" || name == "r":
			target = &runtime
		case name == "image-endpoint" || name == "i":
			target = &image
		default:
			rest = append(rest, global[i])
			continue
		}
		if !hasValue && i+1 < len(global) {
			i++
			value = global[i]
		}
		if strings.TrimSpace(value) == "" {
			return "", "", nil, fmt.Errorf("%s requires a value", strings.TrimLeft(flag, "-"))
		}
		*target = value
	}
	return runtime, image, append(rest, command...), nil
}

func socketPath(value string) string {
	value = strings.TrimSpace(value)
	value = strings.TrimPrefix(value, "unix://")
	return value
}

func checkSocket(socket string) error {
	cleaned := filepath.Clean(socket)
	switch cleaned {
	case "/run/containerd/containerd.sock", "/var/run/containerd/containerd.sock":
		return fmt.Errorf("unsupported containerd socket %s", socket)
	default:
		return nil
	}
}

func checkCNIBin(dir string) error {
	if filepath.Clean(dir) == "/opt/cni/bin" {
		return fmt.Errorf("unsupported cni binary directory %s", dir)
	}
	return nil
}
