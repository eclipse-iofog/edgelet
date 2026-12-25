//go:build linux && cgo

package containerd

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"testing"

	task "github.com/containerd/containerd/api/runtime/task/v2"
	"github.com/containerd/ttrpc"
	"golang.org/x/sys/unix"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// fakeShim answers the task calls and records them.
type fakeShim struct {
	pids  error
	mu    sync.Mutex
	calls []string
}

func (f *fakeShim) method(name string, err error) ttrpc.Method {
	return func(_ context.Context, decode func(any) error) (any, error) {
		request := &task.PidsRequest{}
		if err := decode(request); err != nil {
			return nil, err
		}
		f.mu.Lock()
		f.calls = append(f.calls, name+" "+request.ID)
		f.mu.Unlock()
		return &task.PidsResponse{}, err
	}
}

func (f *fakeShim) serve(t *testing.T, socket string) {
	t.Helper()
	server, err := ttrpc.NewServer()
	if err != nil {
		t.Fatal(err)
	}
	server.Register("containerd.task.v2.Task", map[string]ttrpc.Method{
		"Pids":   f.method("Pids", f.pids),
		"Kill":   f.method("Kill", nil),
		"Wait":   f.method("Wait", nil),
		"Delete": f.method("Delete", nil),
	})
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(t.Context(), listener) }()
	t.Cleanup(func() { _ = server.Close() })
}

// taskFixture is a container directory as containerd leaves it.
func taskFixture(t *testing.T, state, id, shimName, socket, kind string) string {
	t.Helper()
	dir := filepath.Join(state, runtimeV2TaskDirName, "k8s.io", id)
	if err := os.MkdirAll(filepath.Join(dir, "rootfs"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"shim-binary-path": "/usr/bin/" + shimName,
		"bootstrap.json":   fmt.Sprintf(`{"version":2,"address":"unix://%s","protocol":"ttrpc"}`, socket),
		"config.json":      fmt.Sprintf(`{"annotations":{%q:%q}}`, containerTypeKey, kind),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := unix.Mkfifo(filepath.Join(dir, wasmShimLogFile), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestPrepareShims(t *testing.T) {
	const wasm = "containerd-shim-wasmtime-v1"
	unknown := status.Error(codes.NotFound, "/containerd.task.v2.Task/Pids is not supported")
	for _, test := range []struct {
		name, shim, kind string
		pids             error
		dead             bool
		calls            []string
		removed          bool
		logIsFile        bool
	}{
		{name: "answers", shim: wasm, kind: "container", calls: []string{"Pids c"}},
		{name: "does not know the call", shim: wasm, kind: "container", pids: unknown, calls: []string{"Pids c", "Kill c", "Wait c", "Delete c"}, removed: true},
		{name: "sandbox", shim: wasm, kind: "sandbox", pids: unknown},
		{name: "container is gone", shim: wasm, kind: "container", pids: status.Error(codes.NotFound, "c"), calls: []string{"Pids c"}},
		{name: "not implemented", shim: wasm, kind: "container", pids: status.Error(codes.Unimplemented, "Pids is not supported"), calls: []string{"Pids c"}},
		{name: "runc", shim: "containerd-shim-runc-v2", kind: "container", pids: unknown},
		{name: "dead", shim: wasm, kind: "container", dead: true, logIsFile: true},
		{name: "dead runc", shim: "containerd-shim-runc-v2", kind: "container", dead: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			// A socket path is limited to 108 bytes.
			state, err := os.MkdirTemp("/tmp", "ek")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(state) })
			socket := filepath.Join(state, "s")
			dir := taskFixture(t, state, "c", test.shim, socket, test.kind)
			fake := &fakeShim{pids: test.pids}
			if !test.dead {
				fake.serve(t, socket)
			}
			prepareShims(t.Context(), state)
			fake.mu.Lock()
			defer fake.mu.Unlock()
			if !slices.Equal(fake.calls, test.calls) {
				t.Errorf("calls %q, want %q", fake.calls, test.calls)
			}
			if _, err := os.Stat(dir); os.IsNotExist(err) != test.removed {
				t.Errorf("container directory: %v, want removed %t", err, test.removed)
			}
			if test.removed {
				return
			}
			info, err := os.Lstat(filepath.Join(dir, wasmShimLogFile))
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().IsRegular() != test.logIsFile {
				t.Errorf("shim log mode %s, want a file %t", info.Mode(), test.logIsFile)
			}
		})
	}
}

func TestPrepareShimsStopsContainerThatLostItsShim(t *testing.T) {
	const wasm = "containerd-shim-wasmtime-v1"
	useFakeProc(t, []string{"lost", "kept"}, []fakeProcess{
		{pid: 100, parent: 1, cgroup: "0::/k8s.io/lost\n"},
		{pid: 200, parent: 1, cgroup: "0::/k8s.io/kept\n"},
	})
	prevSignal := signalPID
	t.Cleanup(func() { signalPID = prevSignal })
	var signaled []int
	signalPID = func(pid int, _ syscall.Signal) error {
		signaled = append(signaled, pid)
		return os.RemoveAll(filepath.Join(containerProcRoot, strconv.Itoa(pid)))
	}
	// A socket path is limited to 108 bytes.
	state, err := os.MkdirTemp("/tmp", "ek")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(state) })
	socket := filepath.Join(state, "s")
	taskFixture(t, state, "lost", wasm, filepath.Join(state, "gone"), "container")
	taskFixture(t, state, "kept", wasm, socket, "container")
	(&fakeShim{}).serve(t, socket)

	prepareShims(t.Context(), state)
	if !slices.Equal(signaled, []int{100}) {
		t.Fatalf("signaled %v, want only the container without a shim", signaled)
	}
}
