package processmanager

import (
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
)

type invariantMicroserviceManager struct {
	microservice *models.Microservice
}

func (m *invariantMicroserviceManager) GetLatestMicroservices() []*models.Microservice {
	if m.microservice == nil {
		return nil
	}
	return []*models.Microservice{m.microservice}
}

func (m *invariantMicroserviceManager) GetCurrentMicroservices() []*models.Microservice { return nil }

func (m *invariantMicroserviceManager) FindLatestMicroserviceByUUID(uuid string) *models.Microservice {
	if m.microservice != nil && m.microservice.MicroserviceUUID == uuid {
		return m.microservice
	}
	return nil
}

func (m *invariantMicroserviceManager) GetRegistry(_ int) *models.Registry { return nil }

func (m *invariantMicroserviceManager) SetCurrentMicroservices(_ []*models.Microservice) {}

// These tests lock in guard-rail behavior for the process-manager reconciliation path.
func TestShouldContainerBeUpdated_GuardRails(t *testing.T) {
	pm := &ProcessManager{logger: logging.NewModuleLogger(ProcessManagerModuleName)}
	container := &engine.Container{ID: "c1"}
	ms := models.NewMicroservice("ms-1", "nginx:latest")

	// Invariant: never trigger an update while already in-flight.
	ms.SetIsUpdating(true)
	status := models.NewMicroserviceStatusWithState(models.MicroserviceStateRunning)
	if pm.shouldContainerBeUpdated(ms, container, status) {
		t.Fatal("expected false when microservice is already updating")
	}

	// Invariant: explicit rebuild always requests an update and bypasses state checks.
	ms.SetIsUpdating(false)
	ms.Rebuild = true
	if !pm.shouldContainerBeUpdated(ms, container, status) {
		t.Fatal("expected true when rebuild is explicitly requested")
	}
	ms.Rebuild = false

	// Invariant: these transitional states are reconciliation no-op states.
	blockedStates := []models.MicroserviceState{
		models.MicroserviceStateQueued,
		models.MicroserviceStateUpdating,
	}
	for _, st := range blockedStates {
		st := st
		t.Run(string(st), func(t *testing.T) {
			s := models.NewMicroserviceStatusWithState(st)
			if pm.shouldContainerBeUpdated(ms, container, s) {
				t.Fatalf("expected false for guarded transitional state %s", st)
			}
		})
	}
}

func TestExecuteTask_CreateExecIsFacadeOnly(t *testing.T) {
	ms := models.NewMicroservice("ms-1", "nginx:latest")
	pm := &ProcessManager{
		microserviceManager: &invariantMicroserviceManager{microservice: ms},
		logger:              logging.NewModuleLogger(ProcessManagerModuleName),
	}

	// Invariant: TaskActionCreateExec does not execute runtime changes here.
	task := NewContainerTask(TaskActionCreateExec, ms.MicroserviceUUID)
	if err := pm.executeTask(task); err != nil {
		t.Fatalf("expected nil error for create-exec task façade path, got %v", err)
	}
}

// stuckDriftEngine answers the one question the stuck branch asks.
type stuckDriftEngine struct {
	*execTestEngine
	equal bool
}

func (e *stuckDriftEngine) AreMicroserviceAndContainerEqual(_ string, _ *models.Microservice, _ *models.Registry) bool {
	return e.equal
}

// A microservice parked as STUCK_IN_RESTART keeps refusing to recreate the same
// container, and takes a new desired state -- which is what makes a rollback of a
// crash-looping workload possible at all.
func TestShouldContainerBeUpdated_StuckTakesANewDesiredState(t *testing.T) {
	container := &engine.Container{ID: "c1"}
	status := models.NewMicroserviceStatusWithState(models.MicroserviceStateStuckInRestart)

	for _, tc := range []struct {
		name  string
		equal bool
		want  bool
	}{
		{"same spec: still parked", true, false},
		{"new spec: recreate", false, true},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			ms := models.NewMicroservice("ms-stuck", "nginx:latest")
			pm := &ProcessManager{
				logger:              logging.NewModuleLogger(ProcessManagerModuleName),
				engine:              &stuckDriftEngine{execTestEngine: &execTestEngine{}, equal: tc.equal},
				microserviceManager: &invariantMicroserviceManager{microservice: ms},
			}
			if got := pm.shouldContainerBeUpdated(ms, container, status); got != tc.want {
				t.Fatalf("shouldContainerBeUpdated = %v, want %v", got, tc.want)
			}
		})
	}
}

// And the attempts the old, crashing spec used up do not count against the new one.
func TestShouldContainerBeUpdated_StuckClearsTheRestartHistory(t *testing.T) {
	ms := models.NewMicroservice("ms-stuck-clear", "nginx:latest")
	checker := GetRestartStuckChecker()
	for i := 0; i < AbnormalNumberOfRestarts+1; i++ {
		checker.RecordIfNew(ms.MicroserviceUUID) // rc.8: IsStuck no longer records
		checker.ObserveRunning(ms.MicroserviceUUID)
	}
	if !checker.IsStuck(ms.MicroserviceUUID) {
		t.Fatal("expected the microservice to be stuck before the new desired state")
	}
	pm := &ProcessManager{
		logger:              logging.NewModuleLogger(ProcessManagerModuleName),
		engine:              &stuckDriftEngine{execTestEngine: &execTestEngine{}, equal: false},
		microserviceManager: &invariantMicroserviceManager{microservice: ms},
	}
	if !pm.shouldContainerBeUpdated(ms, &engine.Container{ID: "c1"},
		models.NewMicroserviceStatusWithState(models.MicroserviceStateStuckInRestart)) {
		t.Fatal("expected an update for a new desired state")
	}
	if checker.IsStuck(ms.MicroserviceUUID) {
		t.Fatal("expected the restart history to be cleared for the new desired state")
	}
}
