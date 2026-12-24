package processmanager

import (
	"context"
	"errors"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/statusreporter"
	"github.com/eclipse-iofog/edgelet/internal/store"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
)

type rebuildTestMSM struct {
	lifecycleTestMSM
	latest *models.Microservice
}

func (m *rebuildTestMSM) FindLatestMicroserviceByUUID(string) *models.Microservice { return m.latest }

// The Controller sends a rebuild request once. It must be done once, also when Edgelet
// restarts before or after the container is created.
func TestCreateContainerClearsStoredRebuild(t *testing.T) {
	for _, tt := range []struct {
		name       string
		startErr   error
		newRequest bool
		want       bool
	}{
		{name: "created", want: false},
		{name: "start failed", startErr: errors.New("no start"), want: true},
		{name: "new request during the create", newRequest: true, want: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			openLocalReconcileTestDB(t)
			t.Cleanup(func() { statusreporter.GetInstance().ResetProcessManagerStatus() })
			ms := models.NewMicroservice("ms-rebuild", "nginx:latest")
			ms.RegistryID = 1
			ms.Rebuild = true
			other := models.NewMicroservice("ms-other", "nginx:latest")
			other.Rebuild = true
			if err := store.GetInstance().SaveControllerMicroservices([]*models.Microservice{ms, other}); err != nil {
				t.Fatal(err)
			}
			msm := &rebuildTestMSM{lifecycleTestMSM{registry: &models.Registry{URL: "from_cache"}}, ms}
			if tt.newRequest {
				msm.latest = models.NewMicroservice("ms-rebuild", "nginx:latest")
				msm.latest.Rebuild = true
			}
			cm := NewContainerManager(&recreateTestEngine{lifecycleTestEngine: lifecycleTestEngine{startErr: tt.startErr}}, msm, "docker")
			cm.logger = logging.NewModuleLogger("test-container-manager")

			err := cm.createContainerWithPull(context.Background(), ms, false)
			if (err != nil) != (tt.startErr != nil) {
				t.Fatalf("createContainerWithPull: %v", err)
			}

			stored, err := store.GetInstance().LoadControllerMicroservices()
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]bool{}
			for _, m := range stored {
				got[m.MicroserviceUUID] = m.Rebuild
			}
			if got["ms-rebuild"] != tt.want || !got["ms-other"] {
				t.Fatalf("stored rebuild flags %v, want ms-rebuild %v and ms-other true", got, tt.want)
			}
		})
	}
}
