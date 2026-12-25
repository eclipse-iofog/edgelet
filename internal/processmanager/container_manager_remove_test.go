package processmanager

import (
	"context"
	"errors"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/statusreporter"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
	"github.com/eclipse-iofog/edgelet/internal/workloadmeta"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
)

type removeByIDTestEngine struct {
	engine.ContainerEngine
	container engine.Container
}

func (e *removeByIDTestEngine) GetContainerByID(id string) (*engine.Container, error) {
	if e.container.ID == id {
		c := e.container
		return &c, nil
	}
	return nil, nil
}

func (e *removeByIDTestEngine) StopContainer(string) error { return nil }

func (e *removeByIDTestEngine) RemoveContainer(string, bool) error { return nil }

func TestRemoveContainerByID_SetsDeletedForManagedMicroserviceUUID(t *testing.T) {
	openLocalReconcileTestDB(t)
	t.Cleanup(func() { statusreporter.GetInstance().ResetProcessManagerStatus() })

	statusreporter.GetInstance().ResetProcessManagerStatus()
	statusreporter.GetInstance().UpdateProcessManagerStatus(func(pm *models.ProcessManagerStatus) {
		pm.SetMicroservicesState("ms-by-id", models.MicroserviceStateRunning)
	})

	eng := &removeByIDTestEngine{
		container: engine.Container{
			ID: "container-1",
			Labels: map[string]string{
				workloadmeta.LabelAppManagedBy:    workloadmeta.ManagedByValue,
				workloadmeta.LabelMicroserviceUID: "ms-by-id",
				workloadmeta.LabelScope:           workloadmeta.ScopeManaged,
			},
		},
	}
	cm := NewContainerManager(eng, nil, "docker")
	cm.logger = logging.NewModuleLogger("test-container-manager")

	if err := cm.RemoveContainerByID(context.Background(), "container-1", false, false); err != nil {
		t.Fatalf("unexpected remove error: %v", err)
	}

	st := statusreporter.GetInstance().GetProcessManagerStatus().GetMicroserviceStatus("ms-by-id")
	if st == nil || st.Status != models.MicroserviceStateDeleted {
		t.Fatalf("expected deleted status after remove by container id, got %#v", st)
	}
}

type removeLocalTestEngine struct {
	engine.ContainerEngine
	containers map[string]string // container ID to microservice UUID
	removeErr  error
	onStop     func()
}

func (e *removeLocalTestEngine) container(id string) *engine.Container {
	uuid, ok := e.containers[id]
	if !ok {
		return nil
	}
	return &engine.Container{ID: id, Labels: map[string]string{
		workloadmeta.LabelAppManagedBy:    workloadmeta.ManagedByValue,
		workloadmeta.LabelMicroserviceUID: uuid,
	}}
}

func (e *removeLocalTestEngine) GetContainerByID(id string) (*engine.Container, error) {
	return e.container(id), nil
}

func (e *removeLocalTestEngine) GetContainer(uuid string) (*engine.Container, error) {
	for id, owner := range e.containers {
		if owner == uuid {
			return e.container(id), nil
		}
	}
	return nil, nil
}

func (e *removeLocalTestEngine) GetContainerSandboxID(string) (string, error) { return "", nil }

func (e *removeLocalTestEngine) StopContainer(string) error {
	if e.onStop != nil {
		e.onStop()
	}
	return nil
}

func (e *removeLocalTestEngine) RemoveContainer(id string, _ bool) error {
	if e.removeErr != nil {
		return e.removeErr
	}
	delete(e.containers, id)
	return nil
}

func TestRemoveLocalMicroservice(t *testing.T) {
	tests := []struct {
		name       string
		containers map[string]string
		storedID   string
		removeErr  error
		wantErr    bool
		wantLeft   int
	}{
		{name: "stored ID is current", containers: map[string]string{"c1": "ms-1", "other": "ms-2"}, storedID: "c1", wantLeft: 1},
		{name: "stored ID names a removed container", containers: map[string]string{"c2": "ms-1", "other": "ms-2"}, storedID: "c1", wantLeft: 1},
		{name: "no stored ID", containers: map[string]string{"c1": "ms-1", "other": "ms-2"}, wantLeft: 1},
		{name: "already gone", containers: map[string]string{"other": "ms-2"}, storedID: "c1", wantLeft: 1},
		{name: "remove fails", containers: map[string]string{"c1": "ms-1"}, storedID: "c1", removeErr: errors.New("busy"), wantErr: true, wantLeft: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			openLocalReconcileTestDB(t)
			t.Cleanup(func() { statusreporter.GetInstance().ResetProcessManagerStatus() })
			eng := &removeLocalTestEngine{containers: tt.containers, removeErr: tt.removeErr}
			pm := &ProcessManager{logger: logging.NewModuleLogger("test-process-manager"), engine: eng, engineName: "edgelet"}
			pm.containerManager = NewContainerManager(eng, nil, "edgelet")

			if err := pm.RemoveLocalMicroservice("ms-1", tt.storedID); (err != nil) != tt.wantErr {
				t.Fatalf("RemoveLocalMicroservice error = %v, wantErr %v", err, tt.wantErr)
			}
			if len(eng.containers) != tt.wantLeft {
				t.Fatalf("containers left = %v, want %d", eng.containers, tt.wantLeft)
			}
		})
	}
}
