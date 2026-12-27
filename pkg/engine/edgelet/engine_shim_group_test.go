//go:build linux

package edgelet

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"

	"github.com/eclipse-iofog/edgelet/internal/constants"
	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/processmanager"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
	"github.com/eclipse-iofog/edgelet/pkg/engine/edgelet/cri"
)

// slowSandboxes counts pod sandbox starts that run at the same time, per shim group.
type slowSandboxes struct {
	runtimeapi.UnimplementedRuntimeServiceServer
	mu       sync.Mutex
	running  map[string]int
	overlaps atomic.Int32
	total    atomic.Int32
	most     atomic.Int32
	calls    atomic.Int32
	failures []error // of the first calls
}

func (s *slowSandboxes) RunPodSandbox(_ context.Context, r *runtimeapi.RunPodSandboxRequest) (*runtimeapi.RunPodSandboxResponse, error) {
	if n := int(s.calls.Add(1)); n <= len(s.failures) {
		return nil, s.failures[n-1]
	}
	group := r.GetConfig().GetAnnotations()[cri.AnnotationShimGroup]
	s.mu.Lock()
	if s.running[group] > 0 && group != "" {
		s.overlaps.Add(1)
	}
	s.running[group]++
	s.most.Store(max(s.most.Load(), s.total.Add(1)))
	s.mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	s.mu.Lock()
	s.running[group]--
	s.total.Add(-1)
	s.mu.Unlock()
	return &runtimeapi.RunPodSandboxResponse{PodSandboxId: "sandbox"}, nil
}

func newSandboxClient(t *testing.T, service *slowSandboxes) *cri.Client {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "cri.sock")
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	runtimeapi.RegisterRuntimeServiceServer(server, service)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	client, err := cri.NewClient(socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func TestPodsOfOneShimGroupStartOneAfterAnother(t *testing.T) {
	service := &slowSandboxes{running: map[string]int{}}
	e := &Engine{criClient: newSandboxClient(t, service)}

	var starts sync.WaitGroup
	for i := range 12 {
		pod := &runtimeapi.PodSandboxConfig{}
		if i < 9 { // the others have a shim of their own
			cri.SetShimGroup(pod, "shim", i%3)
		}
		starts.Go(func() {
			if id, err := e.runPodSandbox(t.Context(), pod, cri.RuntimeHandlerCrun); err != nil || id != "sandbox" {
				t.Errorf("id=%q err=%v", id, err)
			}
		})
	}
	starts.Wait()
	if n := service.overlaps.Load(); n != 0 {
		t.Errorf("%d pods started while another pod of their group did", n)
	}
	if n := service.most.Load(); n < 2 {
		t.Errorf("at most %d pod started at a time, want different groups in parallel", n)
	}
}

func TestHangingStartDoesNotBlockItsShimGroup(t *testing.T) {
	old := shimGroupWait
	shimGroupWait = 10 * time.Millisecond
	t.Cleanup(func() { shimGroupWait = old })
	e := &Engine{criClient: newSandboxClient(t, &slowSandboxes{running: map[string]int{}})}
	pod := &runtimeapi.PodSandboxConfig{}
	cri.SetShimGroup(pod, "shim", 0)
	e.shimGroupTurn(pod.Annotations[cri.AnnotationShimGroup]) <- struct{}{} // a start that never ends
	if _, err := e.runPodSandbox(t.Context(), pod, cri.RuntimeHandlerCrun); err != nil {
		t.Fatal(err)
	}
}

func TestWaitingPodDoesNotStartInADrain(t *testing.T) {
	processmanager.SetDataPlaneDrainHoldPath(filepath.Join(t.TempDir(), "drain-active"))
	t.Cleanup(func() {
		processmanager.SetDataPlaneDrainHoldPath(filepath.Join(constants.EdgeletRunDir, "drain-active"))
	})
	service := &slowSandboxes{running: map[string]int{}}
	e := &Engine{criClient: newSandboxClient(t, service)}
	pod := &runtimeapi.PodSandboxConfig{}
	cri.SetShimGroup(pod, "shim", 0)
	turn := e.shimGroupTurn(pod.Annotations[cri.AnnotationShimGroup])
	turn <- struct{}{}
	ended := make(chan error, 1)
	go func() {
		_, err := e.runPodSandbox(t.Context(), pod, cri.RuntimeHandlerCrun)
		ended <- err
	}()
	if err := processmanager.BeginDataPlaneDrainHold(); err != nil {
		t.Fatal(err)
	}
	<-turn
	if err := <-ended; !errors.Is(err, engine.ErrReconcilePaused) || service.calls.Load() != 0 {
		t.Fatalf("err=%v calls=%d, want a paused start", err, service.calls.Load())
	}
}

func TestPodJoinsShimThatEnds(t *testing.T) {
	closed := errors.New("failed to start sandbox: failed to create shim task: ttrpc: closed")
	other := errors.New("failed to set up the network")
	for name, tc := range map[string]struct {
		failures []error
		shared   bool
		calls    int32
		ok       bool
	}{
		"shim ends once":       {[]error{closed}, true, 2, true},
		"shim ends each time":  {[]error{closed, closed, closed}, true, 2, false},
		"another error":        {[]error{other}, true, 1, false},
		"pod with an own shim": {[]error{closed}, false, 1, false},
	} {
		t.Run(name, func(t *testing.T) {
			service := &slowSandboxes{running: map[string]int{}, failures: tc.failures}
			e := &Engine{criClient: newSandboxClient(t, service)}
			pod := &runtimeapi.PodSandboxConfig{}
			if tc.shared {
				cri.SetShimGroup(pod, "shim", 0)
			}
			_, err := e.runPodSandbox(t.Context(), pod, cri.RuntimeHandlerCrun)
			if (err == nil) != tc.ok || service.calls.Load() != tc.calls {
				t.Fatalf("err=%v calls=%d, want ok=%v calls=%d", err, service.calls.Load(), tc.ok, tc.calls)
			}
		})
	}
}

func TestShareShim(t *testing.T) {
	write := func(content string) string {
		path := filepath.Join(t.TempDir(), "shim")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	group := func(path string, ms *models.Microservice) string {
		pod := &runtimeapi.PodSandboxConfig{}
		(&Engine{shimPath: path}).shareShim(pod, ms, cri.RuntimeHandlerCrun)
		return pod.GetAnnotations()[cri.AnnotationShimGroup]
	}
	ms := &models.Microservice{MicroserviceUUID: "ms-1"}

	first := group(write("version 1"), ms)
	if first == "" || group(write("version 1"), ms) != first {
		t.Fatalf("the same shim must give the same group, got %q", first)
	}
	if group(write("version 2"), ms) == first {
		t.Fatal("a pod must not join the shim of another version")
	}
	if got := group(filepath.Join(t.TempDir(), "missing"), ms); got != "" {
		t.Fatalf("group without a shim binary: %q", got)
	}
	if got := group(write("version 1"), &models.Microservice{MicroserviceUUID: "r", IsRouter: true}); got != "" {
		t.Fatalf("group of the router: %q", got)
	}
}
