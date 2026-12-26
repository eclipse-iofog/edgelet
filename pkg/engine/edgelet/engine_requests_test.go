//go:build linux

package edgelet

import (
	"context"
	"errors"
	"testing"

	"github.com/containerd/containerd/api/services/tasks/v1"
	"github.com/containerd/containerd/api/types"
	tasktypes "github.com/containerd/containerd/api/types/task"
	"github.com/containerd/containerd/v2/client"
	"github.com/containerd/containerd/v2/core/containers"
	"github.com/containerd/errdefs"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/eclipse-iofog/edgelet/internal/constants"
	"github.com/eclipse-iofog/edgelet/internal/workloadmeta"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
)

// countingContainers and countingTasks stand in for containerd and count requests.
type countingContainers struct {
	containers.Store
	records []containers.Container
	gets    int
}

func (s *countingContainers) List(context.Context, ...string) ([]containers.Container, error) {
	return s.records, nil
}

func (s *countingContainers) Get(_ context.Context, id string) (containers.Container, error) {
	s.gets++
	for _, r := range s.records {
		if r.ID == id {
			return r, nil
		}
	}
	return containers.Container{}, errdefs.ErrNotFound
}

type countingTasks struct {
	tasks.TasksClient
	states map[string]tasktypes.Status
	gets   int
}

func (s *countingTasks) Get(_ context.Context, r *tasks.GetRequest, _ ...grpc.CallOption) (*tasks.GetResponse, error) {
	s.gets++
	state, ok := s.states[r.ContainerID]
	if !ok {
		return nil, status.Error(codes.NotFound, "no task")
	}
	return &tasks.GetResponse{Process: &tasktypes.Process{ID: r.ContainerID, Status: state}}, nil
}

func (s *countingTasks) Metrics(_ context.Context, r *tasks.MetricsRequest, _ ...grpc.CallOption) (*tasks.MetricsResponse, error) {
	resp := &tasks.MetricsResponse{}
	for id := range s.states {
		if r.Filters[0] == "id=="+id {
			resp.Metrics = append(resp.Metrics, &types.Metric{ID: id})
		}
	}
	return resp, nil
}

func newCountingEngine(t *testing.T) (*Engine, *countingContainers, *countingTasks) {
	t.Helper()
	record := func(id, image string) containers.Container {
		return containers.Container{ID: id, Image: image, Labels: map[string]string{workloadmeta.LabelMicroserviceUID: "ms-" + id}}
	}
	store := &countingContainers{records: []containers.Container{
		record("up", "busybox"), record("ended", "busybox"), record("created", "busybox"),
		record("paused", "busybox"), record("removed", "busybox"),
		record("sandbox", constants.EdgeletSandboxImage),
	}}
	service := &countingTasks{states: map[string]tasktypes.Status{
		"up": tasktypes.Status_RUNNING, "ended": tasktypes.Status_STOPPED, "created": tasktypes.Status_CREATED,
		"paused": tasktypes.Status_PAUSED, "sandbox": tasktypes.Status_RUNNING,
	}}
	c, err := client.New("", client.WithServices(client.WithContainerStore(store), client.WithTaskClient(service)))
	if err != nil {
		t.Fatal(err)
	}
	return &Engine{client: c, store: newStateStore()}, store, service
}

func TestGetAllContainers_OneRequestPerContainer(t *testing.T) {
	e, store, service := newCountingEngine(t)
	all, err := e.GetAllContainers()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"up": engine.ContainerStateRunning, "ended": "stopped", "created": "created", "paused": "paused", "removed": "stopped",
	}
	if len(all) != len(want) {
		t.Fatalf("got %d containers, want %d", len(all), len(want))
	}
	for _, c := range all {
		if c.State != want[c.ID] {
			t.Errorf("%s: state %q, want %q", c.ID, c.State, want[c.ID])
		}
	}
	if store.gets != 0 || service.gets != len(want) {
		t.Errorf("%d container and %d task requests, want 0 and %d", store.gets, service.gets, len(want))
	}
}

func TestGetRunningContainers_OnlyRunning(t *testing.T) {
	e, _, _ := newCountingEngine(t)
	running, err := e.GetRunningContainers()
	if err != nil {
		t.Fatal(err)
	}
	if len(running) != 1 || running[0].ID != "up" {
		t.Errorf("got %+v, want only up", running)
	}
}

func TestTaskState_NoTask(t *testing.T) {
	e, _, _ := newCountingEngine(t)
	if _, err := e.taskState(t.Context(), "removed"); !errdefs.IsNotFound(err) {
		t.Errorf("got %v, want not found", err)
	}
}

func TestGetContainerStats_NoTask(t *testing.T) {
	e, _, _ := newCountingEngine(t)
	if _, err := e.GetContainerStats("removed"); !errors.Is(err, errdefs.ErrNotFound) {
		t.Errorf("got %v, want not found", err)
	}
	if _, err := e.GetContainerStats("up"); err != nil {
		t.Errorf("container with a task: %v", err)
	}
}
