package cleanup

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	runtimev1 "k8s.io/cri-api/pkg/apis/runtime/v1"
)

type fakeRuntime struct {
	runtimev1.RuntimeServiceClient

	mu      sync.Mutex
	calls   []string
	grace   map[string]int64
	failing string
}

func (f *fakeRuntime) add(call string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
}

func (*fakeRuntime) ListPodSandbox(context.Context, *runtimev1.ListPodSandboxRequest, ...grpc.CallOption) (*runtimev1.ListPodSandboxResponse, error) {
	pod := func(id string, state runtimev1.PodSandboxState) *runtimev1.PodSandbox {
		return &runtimev1.PodSandbox{Id: id, State: state, Metadata: &runtimev1.PodSandboxMetadata{Name: id, Namespace: "default"}}
	}
	return &runtimev1.ListPodSandboxResponse{Items: []*runtimev1.PodSandbox{
		pod("a", runtimev1.PodSandboxState_SANDBOX_READY),
		pod("b", runtimev1.PodSandboxState_SANDBOX_READY),
		pod("old", runtimev1.PodSandboxState_SANDBOX_NOTREADY),
	}}, nil
}

func (*fakeRuntime) ListContainers(context.Context, *runtimev1.ListContainersRequest, ...grpc.CallOption) (*runtimev1.ListContainersResponse, error) {
	item := func(id, pod, grace string) *runtimev1.Container {
		return &runtimev1.Container{Id: id, PodSandboxId: pod, Metadata: &runtimev1.ContainerMetadata{Name: id}, Annotations: map[string]string{graceKey: grace}}
	}
	return &runtimev1.ListContainersResponse{Containers: []*runtimev1.Container{
		item("a1", "a", "5"), item("a2", "a", "3600"), item("b1", "b", ""),
	}}, nil
}

func (f *fakeRuntime) StopContainer(_ context.Context, req *runtimev1.StopContainerRequest, _ ...grpc.CallOption) (*runtimev1.StopContainerResponse, error) {
	f.add("stop " + req.GetContainerId())
	f.mu.Lock()
	defer f.mu.Unlock()
	f.grace[req.GetContainerId()] = req.GetTimeout()
	return &runtimev1.StopContainerResponse{}, nil
}

func (f *fakeRuntime) StopPodSandbox(_ context.Context, req *runtimev1.StopPodSandboxRequest, _ ...grpc.CallOption) (*runtimev1.StopPodSandboxResponse, error) {
	f.add("sandbox " + req.GetPodSandboxId())
	if req.GetPodSandboxId() == f.failing {
		return nil, errors.New("network is stuck")
	}
	return &runtimev1.StopPodSandboxResponse{}, nil
}

func (f *fakeRuntime) RemovePodSandbox(_ context.Context, req *runtimev1.RemovePodSandboxRequest, _ ...grpc.CallOption) (*runtimev1.RemovePodSandboxResponse, error) {
	f.add("remove " + req.GetPodSandboxId())
	return &runtimev1.RemovePodSandboxResponse{}, nil
}

func TestStopPodsUsesGracePeriods(t *testing.T) {
	fake := &fakeRuntime{grace: map[string]int64{}}
	if err := (Pods{Runtime: fake, MaxGrace: time.Minute, Log: io.Discard}).StopPods(t.Context()); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]int64{"a1": 5, "a2": 60, "b1": 30} {
		if fake.grace[id] != want {
			t.Errorf("%s got %d s, want %d", id, fake.grace[id], want)
		}
	}
	if slices.Contains(fake.calls, "sandbox old") || slices.Contains(fake.calls, "remove a") {
		t.Errorf("calls %v", fake.calls)
	}
	if slices.Index(fake.calls, "sandbox a") < slices.Index(fake.calls, "stop a2") {
		t.Errorf("sandbox stopped before its containers: %v", fake.calls)
	}
}

func TestStopPodsRemovesAndReportsFailure(t *testing.T) {
	fake := &fakeRuntime{grace: map[string]int64{}, failing: "b"}
	err := (Pods{Runtime: fake, MaxGrace: time.Minute, Remove: true, LogDir: t.TempDir(), Log: io.Discard}).StopPods(t.Context())
	if err == nil || !strings.Contains(err.Error(), "default/b") || strings.Contains(err.Error(), "default/a") {
		t.Fatalf("error %v", err)
	}
	for _, want := range []string{"remove a", "sandbox old", "remove old"} {
		if !slices.Contains(fake.calls, want) {
			t.Errorf("no %q in %v", want, fake.calls)
		}
	}
	if slices.Contains(fake.calls, "remove b") {
		t.Error("a pod that did not stop was removed")
	}
}

func TestRemoveLogsOnlyOfPod(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"pods/default_a_1/c", "pods/default_a_2/c", "containers"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{"a_default_c-x.log": "default_a_1", "a_default_c-y.log": "default_a_2"} {
		if err := os.Symlink(filepath.Join(root, "pods", target, "c", "0.log"), filepath.Join(root, "containers", link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := removeLogs(root, filepath.Join(root, "pods", "default_a_1")); err != nil {
		t.Fatal(err)
	}
	if err := removeLogs(root, ""); err != nil {
		t.Fatal(err)
	}
	left, _ := filepath.Glob(filepath.Join(root, "*", "*"))
	want := []string{filepath.Join(root, "containers", "a_default_c-y.log"), filepath.Join(root, "pods", "default_a_2")}
	if !slices.Equal(left, want) {
		t.Fatalf("left %v", left)
	}
}
