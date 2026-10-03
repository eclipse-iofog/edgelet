package processmanager

import (
	"context"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/statusreporter"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
	"github.com/eclipse-iofog/edgelet/internal/workloadmeta"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
)

// stopObservingEngine records whether the microservice was marked in flight at
// the moment its container was stopped.
type stopObservingEngine struct {
	lifecycleTestEngine
	ms             *models.Microservice
	inFlightAtStop bool
	stopped        bool
}

func (e *stopObservingEngine) StopContainer(string) error {
	e.stopped = true
	e.inFlightAtStop = e.ms.GetIsUpdating()
	return nil
}

// A local restart of a managed microservice keeps the reconciler off it from the
// stop on, not only during the recreate: on node-05 a container that took its
// full grace period to stop was started by a reconcile pass while the restart
// recreated it, and one of the two creates failed.
func TestRestartMicroservice_MarksTheMicroserviceInFlightFromTheStop(t *testing.T) {
	t.Cleanup(func() { statusreporter.GetInstance().ResetProcessManagerStatus() })
	captureEvents(t)

	ms := models.NewMicroservice("ms-app", "app:1")
	eng := &stopObservingEngine{
		lifecycleTestEngine: lifecycleTestEngine{workload: &engine.Container{
			ID:    "cid-1",
			Image: "app:1",
			Labels: map[string]string{
				workloadmeta.LabelAppManagedBy:    workloadmeta.ManagedByValue,
				workloadmeta.LabelMicroserviceUID: "ms-app",
			},
		}},
		ms: ms,
	}
	cm := NewContainerManager(eng, &lifecycleTestMSM{registry: &models.Registry{}}, "docker")
	cm.logger = logging.NewModuleLogger("test-container-manager")
	pm := &ProcessManager{
		engineName:          "docker",
		ctx:                 context.Background(),
		logger:              logging.NewModuleLogger(ProcessManagerModuleName),
		microserviceManager: &invariantMicroserviceManager{microservice: ms},
		containerManager:    cm,
		engine:              eng,
		taskQueue:           NewTaskQueue(10),
	}

	_ = pm.RestartMicroservice("ms-app")

	if !eng.stopped {
		t.Fatal("the restart never stopped the container")
	}
	if !eng.inFlightAtStop {
		t.Fatal("the microservice was not in flight while its container stopped: a reconcile pass could start it meanwhile")
	}
	if ms.GetIsUpdating() {
		t.Fatal("the in-flight mark must be cleared when the restart ends")
	}
}
