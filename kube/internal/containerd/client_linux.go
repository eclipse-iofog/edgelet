//go:build linux && cgo

package containerd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"runtime/debug"
	"time"

	"github.com/containerd/containerd/v2/cmd/ctr/app"
	"github.com/urfave/cli/v2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	runtimev1 "k8s.io/cri-api/pkg/apis/runtime/v1"
	"sigs.k8s.io/cri-tools/cmd/crictl"
	"sigs.k8s.io/cri-tools/pkg/version"

	"github.com/eclipse-iofog/edgelet-kube/internal/bundle"
)

// RunCtr runs ctr against the containerd socket.
func RunCtr(args []string) error {
	socket, _, rest, err := clientSockets("ctr", args)
	if err != nil {
		return err
	}
	argv := append([]string{"ctr", "--address", socket}, rest...)
	if err := app.New().Run(argv); err != nil {
		return fmt.Errorf("ctr: %w", err)
	}
	return nil
}

// RunCrictl runs crictl against the containerd CRI socket. The socket goes in
// the environment, where it wins over /etc/crictl.yaml, a file that can belong
// to another runtime on this host. crictl ends the process when it fails.
func RunCrictl(args []string) error {
	runtime, image, rest, err := clientSockets("crictl", args)
	if err != nil {
		return err
	}
	for name, socket := range map[string]string{"CONTAINER_RUNTIME_ENDPOINT": runtime, "IMAGE_SERVICE_ENDPOINT": image} {
		if err := os.Setenv(name, "unix://"+socket); err != nil {
			return fmt.Errorf("crictl: %w", err)
		}
	}
	if err := noCrictlConfig(rest); err != nil {
		return err
	}
	pinCrictlVersion()
	os.Args = append([]string{"crictl"}, rest...)
	crictl.Main()
	return nil
}

// pinCrictlVersion makes crictl --version print the version of its module. ctr
// replaces the version output of every program in this process.
func pinCrictlVersion() {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, module := range info.Deps {
			if module.Path == "sigs.k8s.io/cri-tools" {
				version.Version = module.Version
			}
		}
	}
	cli.VersionPrinter = func(c *cli.Context) {
		_, _ = fmt.Fprintf(c.App.Writer, "%s version %s\n", c.App.Name, c.App.Version)
	}
}

// noCrictlConfig names an empty config file when the host has none. Without it,
// crictl warns about the missing file at every call. With it, a call to a
// stopped server fails at once, because the file sets no retries. The config command keeps
// the default path, because it can create the file.
func noCrictlConfig(args []string) error {
	const file, env = "/etc/crictl.yaml", "CRI_CONFIG_FILE"
	_, command := bundle.GlobalArgs("crictl", args)
	if os.Getenv(env) != "" || len(command) > 0 && command[0] == "config" {
		return nil
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err := os.Setenv(env, os.DevNull); err != nil {
		return fmt.Errorf("crictl: %w", err)
	}
	return nil
}

// RuntimeInfo is the CRI runtime version.
type RuntimeInfo struct {
	// RuntimeName is the runtime that answered the version call.
	RuntimeName string
	// RuntimeVersion is the runtime version.
	RuntimeVersion string
	// RuntimeAPIVersion is the CRI API version.
	RuntimeAPIVersion string
}

// Dial opens a gRPC connection to the containerd socket.
func Dial(socket string) (*grpc.ClientConn, error) {
	if err := checkSocket(socket); err != nil {
		return nil, err
	}
	// The client library writes a warning for each failed connection.
	if _, err := os.Stat(socket); err != nil {
		return nil, fmt.Errorf("containerd socket: %w", err)
	}
	conn, err := grpc.NewClient("passthrough:///containerd",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", socket)
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("dial cri: %w", err)
	}
	return conn, nil
}

// RuntimeVersion calls the CRI version method on socket.
func RuntimeVersion(ctx context.Context, socket string) (RuntimeInfo, error) {
	dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := Dial(socket)
	if err != nil {
		return RuntimeInfo{}, err
	}
	defer func() {
		_ = conn.Close()
	}()
	resp, err := runtimev1.NewRuntimeServiceClient(conn).Version(dialCtx, &runtimev1.VersionRequest{})
	if err != nil {
		return RuntimeInfo{}, fmt.Errorf("cri version: %w", err)
	}
	info := RuntimeInfo{
		RuntimeName:       resp.GetRuntimeName(),
		RuntimeVersion:    resp.GetRuntimeVersion(),
		RuntimeAPIVersion: resp.GetRuntimeApiVersion(),
	}
	if info.RuntimeName == "" && info.RuntimeVersion == "" {
		return RuntimeInfo{}, errors.New("cri version response was empty")
	}
	return info, nil
}
