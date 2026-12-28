//go:build linux

package edgelet

import (
	"context"
	"slices"
	"testing"

	tasktypes "github.com/containerd/containerd/api/types/task"
	"github.com/containerd/containerd/v2/core/containers"
	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"

	"github.com/eclipse-iofog/edgelet/internal/constants"
	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/workloadmeta"
)

func TestHandleSandboxExit(t *testing.T) {
	labels := map[string]string{workloadmeta.LabelMicroserviceUID: "ms-1"}
	sandbox := containers.Container{ID: "sandbox", Image: constants.EdgeletSandboxImage, Labels: labels}
	workload := containers.Container{ID: "workload", Image: "busybox", Labels: labels}
	for _, tt := range []struct {
		name      string
		exited    string
		records   []containers.Container
		sandboxOf string
		want      []string
	}{
		{"shim died", "sandbox", []containers.Container{sandbox, workload}, "sandbox", []string{"wake ms-1 exit", "end workload"}},
		{"microservice removed", "sandbox", []containers.Container{sandbox}, "sandbox", nil},
		{"microservice has a new sandbox", "sandbox", []containers.Container{sandbox, workload}, "newer", nil},
		{"not a sandbox", "workload", []containers.Container{sandbox, workload}, "sandbox", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e, store, service := newCountingEngine(t)
			store.records = tt.records
			service.states = map[string]tasktypes.Status{}
			e.store.set("workload", &containerState{sandboxID: tt.sandboxOf})
			var calls []string
			e.runtimeEventHooks = &runtimeEventHooks{wake: func(uuid, kind string) { calls = append(calls, "wake "+uuid+" "+kind) }}
			prev := stopContainerProcesses
			stopContainerProcesses = func(id string) error {
				calls = append(calls, "end "+id)
				return nil
			}
			t.Cleanup(func() { stopContainerProcesses = prev })

			e.handleSandboxExit(t.Context(), tt.exited)
			if !slices.Equal(calls, tt.want) {
				t.Errorf("calls %v, want %v", calls, tt.want)
			}
		})
	}
}

// A container that containerd still controls must keep running.
func TestWaitTaskGone_TaskStays(t *testing.T) {
	e, _, _ := newCountingEngine(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*lostTaskPollInterval)
	defer cancel()
	if e.waitTaskGone(ctx, "up") {
		t.Fatal("a running task counts as lost")
	}
}

// CRI repeats a failed cleanup later and shows the container as running until then.
func TestGetContainerStatus_LostContainerHasExited(t *testing.T) {
	e, fake := newLeftoverEngine(t, nil)
	fake.state = runtimeapi.ContainerState_CONTAINER_RUNNING
	state := func() models.MicroserviceState {
		t.Helper()
		status, err := e.GetContainerStatus("removed", "ms-removed")
		if err != nil {
			t.Fatal(err)
		}
		return status.Status
	}
	if got := state(); got != models.MicroserviceStateRunning {
		t.Fatalf("container without a lost shim: %s", got)
	}
	e.lostContainers.Store("removed", struct{}{})
	if got := state(); got != models.MicroserviceStateExiting {
		t.Fatalf("container with a lost shim: %s", got)
	}
}
