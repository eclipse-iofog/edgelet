//go:build linux

package edgelet

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"slices"
	"testing"

	"google.golang.org/grpc"
	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"

	"github.com/eclipse-iofog/edgelet/pkg/engine/edgelet/cri"
)

// fakeCRI answers for containerd's CRI plugin and records the order of calls.
type fakeCRI struct {
	runtimeapi.UnimplementedRuntimeServiceServer
	calls []string
	state runtimeapi.ContainerState
}

func (f *fakeCRI) ContainerStatus(context.Context, *runtimeapi.ContainerStatusRequest) (*runtimeapi.ContainerStatusResponse, error) {
	return &runtimeapi.ContainerStatusResponse{Status: &runtimeapi.ContainerStatus{State: f.state}}, nil
}

func (f *fakeCRI) StopContainer(context.Context, *runtimeapi.StopContainerRequest) (*runtimeapi.StopContainerResponse, error) {
	f.calls = append(f.calls, "stop")
	return &runtimeapi.StopContainerResponse{}, nil
}

func (f *fakeCRI) RemoveContainer(context.Context, *runtimeapi.RemoveContainerRequest) (*runtimeapi.RemoveContainerResponse, error) {
	f.calls = append(f.calls, "remove")
	return &runtimeapi.RemoveContainerResponse{}, nil
}

func newLeftoverEngine(t *testing.T, stopErr error) (*Engine, *fakeCRI) {
	t.Helper()
	e, _, _ := newCountingEngine(t)
	fake := &fakeCRI{}
	socket := filepath.Join(t.TempDir(), "cri.sock")
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	runtimeapi.RegisterRuntimeServiceServer(server, fake)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	if e.criClient, err = cri.NewClient(socket); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.criClient.Close() })

	prev := stopContainerProcesses
	stopContainerProcesses = func(id string) error {
		fake.calls = append(fake.calls, "end processes of "+id)
		return stopErr
	}
	t.Cleanup(func() { stopContainerProcesses = prev })
	return e, fake
}

func TestStopAndRemoveContainer_EndLeftoverProcesses(t *testing.T) {
	stillRunning := errors.New("still running")
	want := []string{"stop", "end processes of removed"}
	for name, call := range map[string]func(*Engine) error{
		"stop":   func(e *Engine) error { return e.StopContainer("removed") },
		"kill":   func(e *Engine) error { return e.KillContainer("removed") },
		"remove": func(e *Engine) error { return e.RemoveContainer("removed", true) },
	} {
		t.Run(name, func(t *testing.T) {
			e, fake := newLeftoverEngine(t, stillRunning)
			if err := call(e); !errors.Is(err, stillRunning) {
				t.Errorf("got %v, want the error of the processes", err)
			}
			// A removal must keep the record, or a second copy could start.
			if !slices.Equal(fake.calls, want) {
				t.Errorf("calls %v, want %v", fake.calls, want)
			}
		})
	}
}
