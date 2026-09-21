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

// exitedAfterRebootEngine models what a node sees for its system nats after a
// reboot: the container from before the reboot still exists, CRI reports it as
// CREATED, and starting it fails because it is really EXITED.
type exitedAfterRebootEngine struct {
	lifecycleTestEngine
}

func (e *exitedAfterRebootEngine) GetContainerStatus(string, string) (*models.MicroserviceStatus, error) {
	return &models.MicroserviceStatus{Status: models.MicroserviceStateCreated}, nil
}

func (e *exitedAfterRebootEngine) StartContainer(id string) error {
	return &engine.NonRestartableContainerError{
		ContainerID: id,
		Reason:      engine.CRIReasonContainerExited,
		ExitCode:    255,
		Message:     "failed to set starting state for container: container is in CONTAINER_EXITED state",
	}
}

// While a recreate is waiting in the task queue, further reconcile passes must
// not enqueue another one. Measured on a slow node before this was fixed: nine
// UPDATE tasks for the same microservice in 77 seconds, run one after another for
// the next hour, each recreating a healthy container.
func TestReconcile_DoesNotEnqueueASecondUpdateWhileOneIsPending(t *testing.T) {
	t.Cleanup(func() { statusreporter.GetInstance().ResetProcessManagerStatus() })
	captureEvents(t)

	eng := &exitedAfterRebootEngine{lifecycleTestEngine{
		workload: &engine.Container{
			ID:    "cid-before-reboot",
			Image: "nats:2.14.3",
			Labels: map[string]string{
				workloadmeta.LabelAppManagedBy:    workloadmeta.ManagedByValue,
				workloadmeta.LabelMicroserviceUID: "ms-nats",
			},
		},
	}}
	ms := models.NewMicroservice("ms-nats", "nats:2.14.3")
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

	// The reconciler runs every few seconds; nothing drains the queue here, which
	// is exactly the slow-node case: the first UPDATE has not run yet.
	for pass := 0; pass < 3; pass++ {
		pm.handleLatestMicroservices(&reconcileCycleStats{})
	}

	if got := pm.taskQueue.Size(); got != 1 {
		t.Fatalf("expected exactly one UPDATE queued after three passes, got %d", got)
	}
	task, _ := pm.taskQueue.TryGet()
	if task.Action != TaskActionUpdate || task.MicroserviceUUID != "ms-nats" {
		t.Fatalf("unexpected task %s for %s", task.Action, task.MicroserviceUUID)
	}
	if !ms.GetIsUpdating() {
		t.Fatal("the microservice should be marked in flight while its UPDATE is queued")
	}
}
