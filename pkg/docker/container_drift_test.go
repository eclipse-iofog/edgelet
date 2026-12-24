package docker

import (
	"net/netip"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
)

func TestAreMicroserviceAndContainerEqualComparesNetwork(t *testing.T) {
	for _, tt := range []struct {
		name, mode, attached string
		hostNetwork, want    bool
	}{
		{"docker edgelet network", "edgelet", "edgelet", false, true},
		{"podman edgelet network", "bridge", "edgelet", false, true},
		{"docker default network", "bridge", "bridge", false, false},
		{"podman default network", "bridge", "podman", false, false},
		{"other network", "other", "other", false, false},
		{"host instead of bridge", "host", "host", false, false},
		{"host network", "host", "host", true, true},
		{"docker bridge instead of host", "edgelet", "edgelet", true, false},
		{"podman bridge instead of host", "bridge", "edgelet", true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ms := models.NewMicroservice("ms-network", "org/app:1")
			ms.HostNetworkMode = tt.hostNetwork
			inspect := createdContainerFor(ms)
			inspect.HostConfig.NetworkMode = container.NetworkMode(tt.mode)
			inspect.NetworkSettings = &container.NetworkSettings{
				Networks: map[string]*network.EndpointSettings{tt.attached: {}},
			}
			if got := inspectClient(t, inspect).AreMicroserviceAndContainerEqual("cid", ms, nil); got != tt.want {
				t.Fatalf("equal = %v, want %v", got, tt.want)
			}
		})
	}
}

// Podman drops the port mappings of a container on the host network.
func TestAreMicroserviceAndContainerEqualPortsOnHostNetwork(t *testing.T) {
	ms := models.NewMicroservice("ms-host-ports", "org/app:1")
	ms.HostNetworkMode = true
	ms.PortMappings = []*models.PortMapping{{Outside: 80, Inside: 80}}
	if !inspectClient(t, createdContainerFor(ms)).AreMicroserviceAndContainerEqual("cid", ms, nil) {
		t.Fatal("ports without effect must not recreate the container")
	}
}

func TestAreMicroserviceAndContainerEqualSamePortForTCPAndUDP(t *testing.T) {
	ms := models.NewMicroservice("ms-ports", "org/app:1")
	ms.PortMappings = []*models.PortMapping{
		{Outside: 53, Inside: 53, UDP: true},
		{Outside: 53, Inside: 53},
	}
	inspect := createdContainerFor(ms)
	binding := []network.PortBinding{{HostIP: netip.IPv4Unspecified(), HostPort: "53"}}
	inspect.HostConfig.PortBindings = network.PortMap{
		network.MustParsePort("53/tcp"): binding,
		network.MustParsePort("53/udp"): binding,
	}
	c := &Client{}
	// The engine reports the ports in a map, so the order differs from call to call.
	for range 100 {
		if !c.isPortMappingEqual(inspect, ms) {
			t.Fatal("same ports must be equal in any order")
		}
	}
	ms.PortMappings = []*models.PortMapping{{Outside: 53, Inside: 53}, {Outside: 53, Inside: 53}}
	if c.isPortMappingEqual(inspect, ms) {
		t.Fatal("a changed protocol must be noticed")
	}
}

// createdContainerFor is a container that this version created for ms.
func createdContainerFor(ms *models.Microservice) container.InspectResponse {
	cfg := &container.Config{Image: ms.ImageName}
	hostConfig := &container.HostConfig{NetworkMode: "host"}
	applyWorkloadCreateConfig(cfg, hostConfig, ms, "")
	return container.InspectResponse{ID: "cid", Config: cfg, HostConfig: hostConfig}
}
