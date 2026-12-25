package runtimeapi

import (
	"errors"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/processmanager"
	"github.com/eclipse-iofog/edgelet/internal/workloadmeta"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
)

// deployTestEngine runs onCreate while the container of a deploy is being created.
type deployTestEngine struct {
	engine.ContainerEngine
	containers map[string]string // container ID to microservice UUID
	onCreate   func(uuid string)
	createErr  error
}

func (e *deployTestEngine) FindLocalImage(string, string, bool) (bool, error) { return true, nil }

func (e *deployTestEngine) CreateContainer(ms *models.Microservice, _ string) (string, error) {
	if e.onCreate != nil {
		e.onCreate(ms.MicroserviceUUID)
	}
	if e.createErr != nil {
		return "", e.createErr
	}
	e.containers["new"] = ms.MicroserviceUUID
	return "new", nil
}

func (e *deployTestEngine) StartContainer(string) error { return nil }

func (e *deployTestEngine) StopContainer(string) error { return nil }

func (e *deployTestEngine) RemoveContainer(id string, _ bool) error {
	delete(e.containers, id)
	return nil
}

func (e *deployTestEngine) GetContainerByID(id string) (*engine.Container, error) {
	uuid, ok := e.containers[id]
	if !ok {
		return nil, nil
	}
	return &engine.Container{ID: id, Labels: map[string]string{
		workloadmeta.LabelAppManagedBy:    workloadmeta.ManagedByValue,
		workloadmeta.LabelMicroserviceUID: uuid,
	}}, nil
}

func (e *deployTestEngine) GetContainer(uuid string) (*engine.Container, error) {
	for id, owner := range e.containers {
		if owner == uuid {
			return e.GetContainerByID(id)
		}
	}
	return nil, nil
}

func (e *deployTestEngine) GetContainerSandboxID(string) (string, error) { return "", nil }

func (e *deployTestEngine) GetContainerIPAddress(string) (string, error) { return "", nil }

func (e *deployTestEngine) GetContainerStatus(id, _ string) (*models.MicroserviceStatus, error) {
	return &models.MicroserviceStatus{Status: models.MicroserviceStateRunning, ContainerID: id}, nil
}

func TestApplyLocalManifest_RemovedWhileDeploying(t *testing.T) {
	for name, createErr := range map[string]error{"container created": nil, "create fails": errors.New("no space left")} {
		t.Run(name, func(t *testing.T) {
			f := NewFacade()
			if err := f.db.Open(t.TempDir()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = f.db.Close() })
			eng := &deployTestEngine{containers: map[string]string{}, createErr: createErr}
			processmanager.ConfigureEngineForTest(eng)
			t.Cleanup(processmanager.ResetProcessManagerEngineForTest)
			eng.onCreate = func(uuid string) {
				if _, err := f.RemoveRuntimeMicroservice(uuid); err != nil {
					t.Errorf("rm: %v", err)
				}
			}

			if _, _, err := f.ApplyLocalManifest(testLocalManifestYAML(), "cli", false, nil); err == nil {
				t.Fatal("deploy of a removed microservice reported success")
			}
			if len(eng.containers) != 0 {
				t.Fatalf("containers left: %v", eng.containers)
			}
			items, err := f.db.ListLocalWorkloads()
			if err != nil {
				t.Fatal(err)
			}
			for _, item := range items {
				if item.DesiredState != "deleted" {
					t.Fatalf("the removed microservice is back: %+v", item)
				}
			}
		})
	}
}

func TestApplyLocalManifest_NotRemoved(t *testing.T) {
	f := NewFacade()
	if err := f.db.Open(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.db.Close() })
	eng := &deployTestEngine{containers: map[string]string{}}
	processmanager.ConfigureEngineForTest(eng)
	t.Cleanup(processmanager.ResetProcessManagerEngineForTest)
	uuid, _, err := f.ApplyLocalManifest(testLocalManifestYAML(), "cli", false, nil)
	if err != nil || eng.containers["new"] != uuid {
		t.Fatalf("deploy error %v, containers %v", err, eng.containers)
	}
	if item, err := f.db.GetLocalWorkload(uuid); err != nil || item.DesiredState != "running" || item.ContainerID != "new" {
		t.Fatalf("record %+v, error %v", item, err)
	}
}

func TestLifecycleRefusedWhileDeleting(t *testing.T) {
	f := NewFacade()
	if err := f.db.Open(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.db.Close() })
	if err := f.db.UpsertLocalWorkload(&models.LocalDeployedMicroservice{
		LocalUUID: "ms-1", ApplicationName: "edgelet", MicroserviceName: "one", ManifestYAML: "kind: Microservice",
		ContainerID: "c1", DesiredState: "deleted", RuntimeState: "deleting", Generation: 2,
	}); err != nil {
		t.Fatal(err)
	}
	for name, call := range map[string]func(string) (string, error){
		"start": f.StartRuntimeMicroservice, "stop": f.StopRuntimeMicroservice, "restart": f.RestartRuntimeMicroservice,
	} {
		if _, err := call("ms-1"); err == nil {
			t.Errorf("%s of a microservice that is being removed reported success", name)
		}
		if item, err := f.db.GetLocalWorkload("ms-1"); err != nil || item.DesiredState != "deleted" {
			t.Errorf("%s canceled the removal: %+v, %v", name, item, err)
		}
	}
}
