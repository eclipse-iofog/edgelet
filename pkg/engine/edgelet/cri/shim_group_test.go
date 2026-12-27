//go:build linux

package cri

import (
	"fmt"
	"testing"

	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"

	"github.com/eclipse-iofog/edgelet/internal/models"
)

func TestShimGroup(t *testing.T) {
	used := map[int]bool{}
	for i := range 100 {
		ms := &models.Microservice{MicroserviceUUID: fmt.Sprintf("ms-%d", i)}
		group, ok := ShimGroup(ms, RuntimeHandlerCrun)
		again, _ := ShimGroup(ms, RuntimeHandlerCrun)
		if !ok || group != again || group < 0 || group >= ShimGroups {
			t.Fatalf("%s: group=%d again=%d ok=%v", ms.MicroserviceUUID, group, again, ok)
		}
		used[group] = true
	}
	if len(used) != ShimGroups {
		t.Fatalf("groups in use: %v, want %d", used, ShimGroups)
	}

	for name, tc := range map[string]struct {
		ms      *models.Microservice
		handler string
	}{
		"none":       {nil, RuntimeHandlerCrun},
		"router":     {&models.Microservice{MicroserviceUUID: "a", IsRouter: true}, RuntimeHandlerCrun},
		"nats":       {&models.Microservice{MicroserviceUUID: "a", IsNats: true}, RuntimeHandlerCrun},
		"controller": {&models.Microservice{MicroserviceUUID: "a", IsController: true}, RuntimeHandlerCrun},
		"wasm":       {&models.Microservice{MicroserviceUUID: "a"}, "wasmtime"},
	} {
		if group, ok := ShimGroup(tc.ms, tc.handler); ok {
			t.Errorf("%s shares shim group %d, want its own shim", name, group)
		}
	}
}

func TestSetShimGroup(t *testing.T) {
	group := func(shimID string, n int) string {
		pod := &runtimeapi.PodSandboxConfig{}
		SetShimGroup(pod, shimID, n)
		return pod.Annotations[AnnotationShimGroup]
	}
	if got := group("a", 1); got != "edgelet-a-1" {
		t.Fatalf("group %q", got)
	}
	if group("a", 1) == group("a", 2) || group("a", 1) == group("b", 1) {
		t.Fatal("another number or another shim binary must give another group")
	}
}
