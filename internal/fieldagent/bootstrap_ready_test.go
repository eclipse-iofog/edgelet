package fieldagent

import (
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/processmanager"
	"github.com/eclipse-iofog/edgelet/internal/store"
)

// On a provisioned agent, the first pass has nothing to do until the stored list is loaded.
func TestFirstPassWaitsForStoredMicroservices(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status models.ControllerStatus
		loaded bool
		want   bool
	}{
		{"not provisioned", models.ControllerStatusNotProvisioned, false, true},
		{"provisioned, list not loaded", models.ControllerStatusNotConnected, false, false},
		{"provisioned, list loaded", models.ControllerStatusNotConnected, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			openFieldAgentTestDB(t)
			if err := store.GetInstance().UpsertLocalWorkload(&models.LocalDeployedMicroservice{
				LocalUUID:        "local-1",
				ApplicationName:  "edgelet",
				MicroserviceName: "local-ms",
				ManifestYAML:     "kind: Microservice",
				ImageName:        "busybox:latest",
				DesiredState:     "running",
				Generation:       1,
			}); err != nil {
				t.Fatal(err)
			}
			pm := processmanager.NewProcessManagerForHandlerTest(nil)
			fa := &FieldAgent{state: NewState(), processManager: pm}
			fa.state.SetControllerStatus(tc.status)
			fa.setBootstrapCacheLoaded(tc.loaded)
			fa.OnProcessManagerReady()
			if got := pm.ReconcilePending("local-1"); got != tc.want {
				t.Fatalf("first pass requested: %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMicroserviceListKnown(t *testing.T) {
	openFieldAgentTestDB(t)
	fa := &FieldAgent{state: NewState()}
	fa.state.SetControllerStatus(models.ControllerStatusNotProvisioned)
	if !fa.MicroserviceListKnown() {
		t.Fatal("an agent without a Controller has no list to wait for")
	}
	fa.state.SetControllerStatus(models.ControllerStatusNotConnected)
	if _, err := fa.loadMicroservices(true); err != nil {
		t.Fatal(err)
	}
	if fa.MicroserviceListKnown() {
		t.Fatal("an empty store and no Controller count as a list")
	}
	fa.setLatestMicroservices(nil)
	if !fa.MicroserviceListKnown() {
		t.Fatal("an empty list from the Controller does not count")
	}
}
