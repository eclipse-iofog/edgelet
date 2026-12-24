//go:build linux && cgo

package containerd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	task "github.com/containerd/containerd/api/runtime/task/v2"
	"github.com/containerd/containerd/v2/core/mount"
	"github.com/containerd/containerd/v2/pkg/shim"
	"github.com/containerd/ttrpc"
	"golang.org/x/sys/unix"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	// shimCallTimeout limits one call to a shim.
	shimCallTimeout = 3 * time.Second
	// shimStopTimeout limits how long a container gets to end after SIGKILL.
	shimStopTimeout = 5 * time.Second
	// containerTypeKey tells a pod sandbox from a container of the pod.
	containerTypeKey = "io.kubernetes.cri.container-type"
)

// prepareShims readies the running containers for a containerd start. It is
// called while containerd is stopped.
//
// Containerd asks every shim for the processes of its container and keeps the
// container when the shim names them. Shims built on the Rust shim library
// answer "not found" when they do not know that call. Containerd then drops
// the container and leaves it running, and Edgelet starts a second one. Such
// a container is stopped here, so that Edgelet starts it once.
//
// When such a shim has ended, its cleanup command waits for a reader of the
// shim log pipe, and containerd waits for the command. The pipe is replaced
// by a file, so that the command ends.
//
// Containers of runc shims, and of every shim that answers, keep running.
func prepareShims(ctx context.Context, state string) {
	dirs, _ := filepath.Glob(filepath.Join(state, runtimeV2TaskDirName, "*", "*"))
	var group sync.WaitGroup
	for _, dir := range dirs {
		if strings.HasPrefix(filepath.Base(dir), ".") || isRuncShim(dir) {
			continue
		}
		group.Go(func() {
			if err := prepareShim(ctx, dir); err != nil {
				logger.Warnf("Container %s before containerd start: %v", filepath.Base(dir), err)
			}
		})
	}
	group.Wait()
}

// isRuncShim reports whether the container in dir runs under the runc shim.
// A directory that does not name its shim is left to containerd as well.
func isRuncShim(dir string) bool {
	path, err := os.ReadFile(filepath.Join(dir, "shim-binary-path")) // #nosec G304 -- file in the containerd state directory
	return err != nil || strings.HasPrefix(filepath.Base(string(path)), "containerd-shim-runc-")
}

func prepareShim(ctx context.Context, dir string) error {
	id := filepath.Base(dir)
	client, service, err := connectShim(dir)
	if errors.Is(err, errShimProtocol) {
		return nil
	}
	if err != nil {
		// The container can outlive its shim. No containerd can take it over then.
		return errors.Join(stopContainers(id, DefaultShimReapBudgetCap), replaceLogPipe(dir))
	}
	defer func() { _ = client.Close() }()
	if isSandbox(dir) {
		// Containerd keeps a sandbox whatever the shim answers.
		return nil
	}
	call, cancel := context.WithTimeout(ctx, shimCallTimeout)
	defer cancel()
	err = client.Call(call, service, "Pids", &task.PidsRequest{ID: id}, &task.PidsResponse{})
	if !unknownCall(err) {
		return nil
	}
	if err := stopContainer(ctx, client, service, id); err != nil {
		return fmt.Errorf("stop a container that cannot be kept: %w", err)
	}
	if err := removeTaskDir(dir); err != nil {
		return err
	}
	logger.Warnf("Container %s: its shim cannot hand it to a new containerd, stopped it so that it starts once", id)
	return nil
}

// unknownCall reports whether a shim answered that it does not have the call,
// with the code for a missing container.
func unknownCall(err error) bool {
	return status.Code(err) == codes.NotFound && strings.HasSuffix(status.Convert(err).Message(), " is not supported")
}

// errShimProtocol is a shim that does not speak ttrpc.
var errShimProtocol = errors.New("shim does not use ttrpc")

// connectShim connects to the shim of the container in dir and returns the
// name of its task service.
func connectShim(dir string) (*ttrpc.Client, string, error) {
	body, err := os.ReadFile(filepath.Join(dir, "bootstrap.json")) // #nosec G304 -- file in the containerd state directory
	if err != nil {
		return nil, "", fmt.Errorf("read shim address: %w", err)
	}
	var params struct {
		Version  int    `json:"version"`
		Address  string `json:"address"`
		Protocol string `json:"protocol"`
	}
	if err := json.Unmarshal(body, &params); err != nil {
		return nil, "", fmt.Errorf("read shim address: %w", err)
	}
	if params.Protocol != "ttrpc" {
		return nil, "", errShimProtocol
	}
	conn, err := shim.AnonDialer(params.Address, shimCallTimeout)
	if err != nil {
		return nil, "", fmt.Errorf("connect to shim: %w", err)
	}
	// Versions 2 and 3 have the same messages.
	return ttrpc.NewClient(conn), fmt.Sprintf("containerd.task.v%d.Task", params.Version), nil
}

func isSandbox(dir string) bool {
	body, err := os.ReadFile(filepath.Join(dir, "config.json")) // #nosec G304 -- file in the containerd state directory
	if err != nil {
		return false
	}
	var spec struct {
		Annotations map[string]string `json:"annotations"`
	}
	return json.Unmarshal(body, &spec) == nil && spec.Annotations[containerTypeKey] == "sandbox"
}

// stopContainer ends the container and removes it from its shim. The shim
// keeps running for the pod sandbox.
func stopContainer(ctx context.Context, client *ttrpc.Client, service, id string) error {
	end := func(signal unix.Signal, timeout time.Duration) error {
		call, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		// A container that has ended cannot be signaled. Wait returns for it.
		killErr := client.Call(call, service, "Kill", &task.KillRequest{ID: id, Signal: uint32(signal), All: true}, &task.DeleteResponse{}) // #nosec G115 -- SIGTERM or SIGKILL
		if err := client.Call(call, service, "Wait", &task.WaitRequest{ID: id}, &task.WaitResponse{}); err != nil {
			return errors.Join(killErr, err)
		}
		return nil
	}
	if err := end(unix.SIGTERM, containerStopGraceCap); err != nil {
		if err := end(unix.SIGKILL, shimStopTimeout); err != nil {
			return err
		}
	}
	call, cancel := context.WithTimeout(ctx, shimCallTimeout)
	defer cancel()
	return client.Call(call, service, "Delete", &task.DeleteRequest{ID: id}, &task.DeleteResponse{})
}

// removeTaskDir removes the container directory once nothing is mounted in it.
func removeTaskDir(dir string) error {
	if err := mount.UnmountRecursive(filepath.Join(dir, "rootfs"), unix.MNT_DETACH); err != nil {
		return fmt.Errorf("unmount container: %w", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("remove container directory: %w", err)
	}
	return nil
}

func replaceLogPipe(dir string) error {
	path := filepath.Join(dir, wasmShimLogFile)
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		return nil //nolint:nilerr // nothing to wait for without a pipe
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("replace shim log: %w", err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		return fmt.Errorf("replace shim log: %w", err)
	}
	return nil
}
