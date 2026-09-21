package statusreporter

import (
	"errors"
	"strings"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/config"
	"github.com/eclipse-iofog/edgelet/internal/models"
)

func TestGetStatusReport_IncludesAvailableNetworkInterfacesAfterSystemTotalCPU(t *testing.T) {
	report := GetInstance().GetStatusReport()

	totalCPUIdx := strings.Index(report, "System Total CPU")
	availableInterfacesIdx := strings.Index(report, "Available Network Interfaces")
	if totalCPUIdx == -1 {
		t.Fatalf("expected System Total CPU line in report, got:\n%s", report)
	}
	if availableInterfacesIdx == -1 {
		t.Fatalf("expected Available Network Interfaces line in report, got:\n%s", report)
	}
	if availableInterfacesIdx < totalCPUIdx {
		t.Fatalf("expected Available Network Interfaces after System Total CPU, got:\n%s", report)
	}
}

func TestGetStatusReport_IncludesAvailableRuntimes(t *testing.T) {
	cfg := config.GetInstance()
	originalEngine := cfg.ContainerEngine
	cfg.ContainerEngine = "docker"
	t.Cleanup(func() {
		cfg.ContainerEngine = originalEngine
	})

	report := GetInstance().GetStatusReport()
	if !strings.Contains(report, "Available Runtimes          : docker") {
		t.Fatalf("expected available runtimes line in report, got:\n%s", report)
	}
	runtimesIdx := strings.Index(report, "Available Runtimes")
	classesIdx := strings.Index(report, "Runtime Classes")
	cdiIdx := strings.Index(report, "Available CDI Devices")
	if runtimesIdx == -1 || classesIdx < runtimesIdx || cdiIdx < classesIdx {
		t.Fatalf("expected runtime classes and CDI after available runtimes, got:\n%s", report)
	}
}

func TestGetAvailableRuntimes_DeterministicByEngineAndEmbeddedMode(t *testing.T) {
	originalLister := listRuntimeClassesForStatus
	originalExternal := listExternalRuntimesForStatus
	originalCatalog := listCatalogRuntimesForStatus
	originalConfigured := listConfiguredContainerdRuntimes
	t.Cleanup(func() {
		listRuntimeClassesForStatus = originalLister
		listExternalRuntimesForStatus = originalExternal
		listCatalogRuntimesForStatus = originalCatalog
		listConfiguredContainerdRuntimes = originalConfigured
	})
	// The containerd config is unreadable here, as on any host without an
	// embedded engine: runtimes are then judged on their RuntimeClass alone.
	listConfiguredContainerdRuntimes = func() (map[string]struct{}, bool) { return nil, false }

	listExternalRuntimesForStatus = func(engineName string) ([]string, error) {
		switch engineName {
		case "docker":
			return []string{"runc", "crun", "runc"}, nil
		case "podman":
			return []string{"crun", "runc", "crun"}, nil
		default:
			return nil, nil
		}
	}
	listRuntimeClassesForStatus = func() ([]*models.LocalRuntimeClass, error) {
		return []*models.LocalRuntimeClass{
			{Name: "edgelet-wasmtime", RuntimeName: "edgelet-wasmtime"},
			{Name: "spin", RuntimeName: "spin"},
		}, nil
	}
	listCatalogRuntimesForStatus = func() []string {
		return []string{"spin", "runc"}
	}

	runtimes := getAvailableRuntimesForEngine("docker", false)
	if strings.Join(runtimes, ",") != "crun,runc" {
		t.Fatalf("expected docker runtime list, got: %v", runtimes)
	}

	runtimes = getAvailableRuntimesForEngine("podman", false)
	if strings.Join(runtimes, ",") != "crun,runc" {
		t.Fatalf("expected podman runtime list, got: %v", runtimes)
	}

	runtimes = getAvailableRuntimesForEngine("edgelet", false)
	if strings.Join(runtimes, ",") != "crun" {
		t.Fatalf("expected baseline edgelet runtimes without embedded mode, got: %v", runtimes)
	}

	// "runc" is in the catalog (its binary is in PATH) but no RuntimeClass answers
	// to it, so a microservice asking for it would fail with "unknown runtime
	// class". It used to be advertised anyway; it is not any more.
	runtimes = getAvailableRuntimesForEngine("edgelet", true)
	if strings.Join(runtimes, ",") != "crun,edgelet-wasmtime,spin" {
		t.Fatalf("expected embedded edgelet runtimes backed by a runtime class, got: %v", runtimes)
	}

	// With the running containerd's config readable, a class whose runtime it
	// was not started with is not advertised either.
	listConfiguredContainerdRuntimes = func() (map[string]struct{}, bool) {
		return map[string]struct{}{"crun": {}, "spin": {}}, true
	}
	runtimes = getAvailableRuntimesForEngine("edgelet", true)
	if strings.Join(runtimes, ",") != "crun,spin" {
		t.Fatalf("expected only runtimes the running containerd knows, got: %v", runtimes)
	}
}

// The three states a Wasm shim went through on a lab node, in order. Only the
// last one can run a workload, so only the last one may be advertised.
func TestGetAvailableRuntimes_AdvertisesOnlyWhatTheNodeCanRun(t *testing.T) {
	originalLister := listRuntimeClassesForStatus
	originalCatalog := listCatalogRuntimesForStatus
	originalConfigured := listConfiguredContainerdRuntimes
	t.Cleanup(func() {
		listRuntimeClassesForStatus = originalLister
		listCatalogRuntimesForStatus = originalCatalog
		listConfiguredContainerdRuntimes = originalConfigured
	})
	listCatalogRuntimesForStatus = func() []string { return []string{"wasmtime"} }

	cases := []struct {
		name       string
		classes    []*models.LocalRuntimeClass
		configured map[string]struct{}
		want       string
	}{
		{"shim in PATH, no RuntimeClass", nil,
			map[string]struct{}{"crun": {}}, "crun"},
		{"RuntimeClass created, containerd started before the shim", []*models.LocalRuntimeClass{{Name: "wasmtime", Handler: "wasmtime"}},
			map[string]struct{}{"crun": {}}, "crun"},
		{"after the node restarted", []*models.LocalRuntimeClass{{Name: "wasmtime", Handler: "wasmtime"}},
			map[string]struct{}{"crun": {}, "wasmtime": {}}, "crun,wasmtime"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			classes, configured := tc.classes, tc.configured
			listRuntimeClassesForStatus = func() ([]*models.LocalRuntimeClass, error) { return classes, nil }
			listConfiguredContainerdRuntimes = func() (map[string]struct{}, bool) { return configured, true }
			if got := strings.Join(getAvailableRuntimesForEngine("edgelet", true), ","); got != tc.want {
				t.Fatalf("advertised %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParseConfiguredRuntimes_ReadsTheSectionsContainerdIsStartedWith(t *testing.T) {
	// Shape of /var/lib/edgelet-containerd/config.toml as written on a node.
	toml := `
      [plugins."io.containerd.cri.v1.runtime".containerd.runtimes]
        [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.crun]
          runtime_type = "io.containerd.runc.v2"
          [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.crun.options]
            BinaryName = "crun"
        [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.wasmtime]
          runtime_type = "io.containerd.wasmtime.v1"
`
	got := parseConfiguredRuntimes(toml)
	for _, want := range []string{"crun", "wasmtime"} {
		if _, ok := got[want]; !ok {
			t.Fatalf("missing %q in %v", want, got)
		}
	}
	if _, ok := got["options"]; ok {
		t.Fatalf("a runtime's options table was read as a runtime: %v", got)
	}
}

func TestGetAppliedRuntimeClasses_SortedAppliedOnly(t *testing.T) {
	cfg := config.GetInstance()
	originalEngine := cfg.ContainerEngine
	originalLister := listRuntimeClassesForStatus
	t.Cleanup(func() {
		cfg.ContainerEngine = originalEngine
		listRuntimeClassesForStatus = originalLister
	})

	listRuntimeClassesForStatus = func() ([]*models.LocalRuntimeClass, error) {
		return []*models.LocalRuntimeClass{
			{Name: "spin", Handler: "spin", Source: models.RuntimeClassSourceManaged},
			{Name: "nvidia", Handler: "nvidia", Source: models.RuntimeClassSourceLocal},
		}, nil
	}

	cfg.ContainerEngine = "docker"
	if got := GetAppliedRuntimeClasses(); len(got) != 0 {
		t.Fatalf("docker classes want [], got %#v", got)
	}

	cfg.ContainerEngine = "edgelet"
	got := GetAppliedRuntimeClasses()
	if len(got) != 2 || got[0].Name != "nvidia" || got[0].Source != models.RuntimeClassSourceLocal {
		t.Fatalf("expected nvidia local first, got %#v", got)
	}
	if got[1].Name != "spin" || got[1].Source != models.RuntimeClassSourceManaged {
		t.Fatalf("expected spin managed second, got %#v", got)
	}
}

func TestGetAvailableCDIDevices_DockerEmpty(t *testing.T) {
	cfg := config.GetInstance()
	originalEngine := cfg.ContainerEngine
	cfg.ContainerEngine = "docker"
	t.Cleanup(func() { cfg.ContainerEngine = originalEngine })
	got := GetAvailableCDIDevices()
	if got == nil || len(got) != 0 {
		t.Fatalf("expected empty CDI list for docker, got %#v", got)
	}
}

func TestGetAvailableRuntimes_ExternalEngineFallbackOnInfoErrorOrEmpty(t *testing.T) {
	originalExternal := listExternalRuntimesForStatus
	t.Cleanup(func() {
		listExternalRuntimesForStatus = originalExternal
	})

	listExternalRuntimesForStatus = func(engineName string) ([]string, error) {
		if engineName == "docker" {
			return nil, errors.New("daemon unavailable")
		}
		return []string{}, nil
	}

	runtimes := getAvailableRuntimesForEngine("docker", false)
	if strings.Join(runtimes, ",") != "docker" {
		t.Fatalf("expected docker fallback runtime list, got: %v", runtimes)
	}

	runtimes = getAvailableRuntimesForEngine("podman", false)
	if strings.Join(runtimes, ",") != "podman" {
		t.Fatalf("expected podman fallback runtime list, got: %v", runtimes)
	}
}

func TestDaemonOperational(t *testing.T) {
	sr := GetInstance()
	for _, tc := range []struct {
		status models.ModuleStatus
		want   bool
	}{
		{models.ModuleStatusStarting, false},
		{models.ModuleStatusRunning, true},
		{models.ModuleStatusWarning, true},
		{models.ModuleStatusStopped, false},
	} {
		sr.UpdateSupervisorStatus(func(s *models.SupervisorStatus) {
			s.SetDaemonStatus(tc.status)
		})
		if got := sr.DaemonOperational(); got != tc.want {
			t.Fatalf("status=%s got=%v want=%v", tc.status, got, tc.want)
		}
	}
}
