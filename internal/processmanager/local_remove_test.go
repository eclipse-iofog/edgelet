package processmanager

import (
	"errors"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/statusreporter"
	"github.com/eclipse-iofog/edgelet/internal/store"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
)

// removeDuringCreateEngine runs onCreate while a container is being created.
type removeDuringCreateEngine struct {
	removeLocalTestEngine
	onCreate func()
	created  int
}

func (e *removeDuringCreateEngine) FindLocalImage(string, string, bool) (bool, error) {
	return true, nil
}

func (e *removeDuringCreateEngine) PullImage(string, *models.Registry, *engine.PullImageOptions) error {
	return nil
}

func (e *removeDuringCreateEngine) CreateContainer(ms *models.Microservice, _ string) (string, error) {
	e.created++
	if e.onCreate != nil {
		e.onCreate()
	}
	e.containers["new"] = ms.MicroserviceUUID
	return "new", nil
}

func (e *removeDuringCreateEngine) StartContainer(string) error { return nil }

func (e *removeDuringCreateEngine) GetContainerIPAddress(string) (string, error) { return "", nil }

func (e *removeDuringCreateEngine) GetContainerStatus(id, _ string) (*models.MicroserviceStatus, error) {
	return &models.MicroserviceStatus{Status: models.MicroserviceStateRunning, ContainerID: id}, nil
}

func TestLocalMicroserviceRemovedWhileItsContainerIsCreated(t *testing.T) {
	const uuid = "ms-1"
	get := func() *models.LocalDeployedMicroservice { return loadLocalWorkload(uuid) }
	paths := map[string]func(pm *ProcessManager) error{
		"recreate": func(pm *ProcessManager) error {
			_, err := pm.recreateMicroservice(uuid, false)
			return err
		},
		"reconcile recreate": func(pm *ProcessManager) error { return pm.recreateLocalDeployment(get(), false, 1) },
		"reconcile launch": func(pm *ProcessManager) error {
			pm.launchLocalDeployment(get(), 1)
			return nil
		},
	}
	removals := map[string]struct {
		during    func(t *testing.T)
		wantLeft  int
		wantState string
	}{
		"not removed": {during: func(*testing.T) {}, wantLeft: 1, wantState: "running"},
		"record gone": {during: func(t *testing.T) {
			if err := store.GetInstance().DeleteLocalWorkload(uuid); err != nil {
				t.Error(err)
			}
		}},
		"removal in progress": {during: func(t *testing.T) {
			item := get()
			item.DesiredState = "deleted"
			item.Generation++
			if err := store.GetInstance().UpsertLocalWorkload(item); err != nil {
				t.Error(err)
			}
		}, wantState: "deleted"},
	}
	for pathName, run := range paths {
		for removalName, removal := range removals {
			t.Run(pathName+"/"+removalName, func(t *testing.T) {
				openLocalReconcileTestDB(t)
				t.Cleanup(func() { statusreporter.GetInstance().ResetProcessManagerStatus() })
				if err := store.GetInstance().UpsertLocalWorkload(&models.LocalDeployedMicroservice{
					LocalUUID: uuid, ManifestYAML: minimalLocalManifestYAML(), DesiredState: "running", Generation: 1,
				}); err != nil {
					t.Fatal(err)
				}
				eng := &removeDuringCreateEngine{
					removeLocalTestEngine: removeLocalTestEngine{containers: map[string]string{}},
					onCreate:              func() { removal.during(t) },
				}
				pm := &ProcessManager{logger: logging.NewModuleLogger("test-process-manager"), engine: eng, engineName: "edgelet"}
				pm.containerManager = NewContainerManager(eng, &lifecycleTestMSM{registry: &models.Registry{URL: "docker.io"}}, "edgelet")

				err := run(pm)

				if eng.created != 1 {
					t.Fatalf("created %d containers, want 1 (error %v)", eng.created, err)
				}
				if len(eng.containers) != removal.wantLeft {
					t.Fatalf("containers left = %v, want %d", eng.containers, removal.wantLeft)
				}
				item := get()
				if (item == nil) != (removal.wantState == "") || (item != nil && item.DesiredState != removal.wantState) {
					t.Fatalf("record = %+v, want desired state %q", item, removal.wantState)
				}
			})
		}
	}
}

func TestRecreateSkipsMicroserviceThatIsBeingRemoved(t *testing.T) {
	openLocalReconcileTestDB(t)
	if err := store.GetInstance().UpsertLocalWorkload(&models.LocalDeployedMicroservice{
		LocalUUID: "ms-1", ManifestYAML: minimalLocalManifestYAML(), DesiredState: "deleted", Generation: 2,
	}); err != nil {
		t.Fatal(err)
	}
	eng := &removeDuringCreateEngine{removeLocalTestEngine: removeLocalTestEngine{containers: map[string]string{}}}
	pm := &ProcessManager{logger: logging.NewModuleLogger("test-process-manager"), engine: eng, engineName: "edgelet"}
	pm.containerManager = NewContainerManager(eng, &lifecycleTestMSM{registry: &models.Registry{URL: "docker.io"}}, "edgelet")
	if _, err := pm.recreateMicroservice("ms-1", false); err == nil || eng.created != 0 {
		t.Fatalf("created %d containers, error %v", eng.created, err)
	}
}

func TestReconcileRetriesFailedRemoval(t *testing.T) {
	openLocalReconcileTestDB(t)
	t.Cleanup(func() { statusreporter.GetInstance().ResetProcessManagerStatus() })
	item := &models.LocalDeployedMicroservice{
		LocalUUID: "ms-1", ManifestYAML: minimalLocalManifestYAML(), DesiredState: "deleted", RuntimeState: "deleting", ContainerID: "c1", Generation: 2,
	}
	if err := store.GetInstance().UpsertLocalWorkload(item); err != nil {
		t.Fatal(err)
	}
	eng := &removeLocalTestEngine{containers: map[string]string{"c1": "ms-1"}, removeErr: errors.New("busy")}
	pm := &ProcessManager{logger: logging.NewModuleLogger("test-process-manager"), engine: eng, engineName: "edgelet"}
	pm.containerManager = NewContainerManager(eng, nil, "edgelet")

	pm.reconcileOneLocalDeployment(item)
	if loadLocalWorkload("ms-1") == nil || len(eng.containers) != 1 {
		t.Fatal("a failed removal must keep the record")
	}
	eng.removeErr = nil
	pm.reconcileOneLocalDeployment(item)
	if loadLocalWorkload("ms-1") != nil || len(eng.containers) != 0 {
		t.Fatalf("record %+v, containers %v left", loadLocalWorkload("ms-1"), eng.containers)
	}
}

func TestFinishLocalMicroserviceRemoval(t *testing.T) {
	tests := []struct {
		name       string
		requested  bool
		recordBack bool
		removeErr  error
		wantRecord bool
		wantLeft   int
	}{
		{name: "container removed", requested: true},
		{name: "container stays", requested: true, removeErr: errors.New("busy"), wantRecord: true, wantLeft: 1},
		{name: "record is back", requested: true, recordBack: true, wantRecord: true},
		{name: "redeploy, not a removal", removeErr: errors.New("busy"), wantLeft: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			openLocalReconcileTestDB(t)
			t.Cleanup(func() { statusreporter.GetInstance().ResetProcessManagerStatus() })
			eng := &removeLocalTestEngine{containers: map[string]string{}}
			pm := &ProcessManager{logger: logging.NewModuleLogger("test-process-manager"), engine: eng, engineName: "edgelet"}
			pm.containerManager = NewContainerManager(eng, nil, "edgelet")
			if tt.requested {
				if err := pm.RemoveLocalMicroservice("ms-1", ""); err != nil {
					t.Fatal(err)
				}
			}
			eng.containers["new"] = "ms-1"
			eng.removeErr = tt.removeErr
			eng.onStop = func() {
				if stored := loadLocalWorkload("ms-1"); stored != nil && !stored.IsDeleting() {
					t.Errorf("record says %q while the container stops, a reconcile would restart it", stored.DesiredState)
				}
			}
			item := &models.LocalDeployedMicroservice{LocalUUID: "ms-1", ManifestYAML: minimalLocalManifestYAML(), DesiredState: "running", Generation: 1}
			if tt.recordBack {
				if err := store.GetInstance().UpsertLocalWorkload(item); err != nil {
					t.Fatal(err)
				}
			}

			pm.FinishLocalMicroserviceRemoval(item, "new")

			stored := loadLocalWorkload("ms-1")
			if (stored != nil) != tt.wantRecord || (stored != nil && !stored.IsDeleting()) {
				t.Fatalf("record = %+v, want a deleting record: %v", stored, tt.wantRecord)
			}
			if len(eng.containers) != tt.wantLeft {
				t.Fatalf("containers left = %v, want %d", eng.containers, tt.wantLeft)
			}
			if stored == nil {
				return
			}
			eng.removeErr = nil
			pm.reconcileOneLocalDeployment(stored)
			if loadLocalWorkload("ms-1") != nil || len(eng.containers) != 0 {
				t.Fatalf("reconcile left record %+v, containers %v", loadLocalWorkload("ms-1"), eng.containers)
			}
		})
	}
}

func TestReconcileKeepsDeletingWhenLookupFails(t *testing.T) {
	openLocalReconcileTestDB(t)
	item := &models.LocalDeployedMicroservice{
		LocalUUID: "ms-1", ManifestYAML: minimalLocalManifestYAML(), DesiredState: "deleted", RuntimeState: "deleting", Generation: 2,
	}
	if err := store.GetInstance().UpsertLocalWorkload(item); err != nil {
		t.Fatal(err)
	}
	eng := &failingLookupEngine{}
	pm := &ProcessManager{logger: logging.NewModuleLogger("test-process-manager"), engine: eng, engineName: "edgelet"}
	pm.containerManager = NewContainerManager(eng, nil, "edgelet")
	pm.reconcileOneLocalDeployment(item)
	if got := loadLocalWorkload("ms-1"); got == nil || !got.IsDeleting() {
		t.Fatalf("record = %+v, want deleting", got)
	}
}

type failingLookupEngine struct{ engine.ContainerEngine }

func (failingLookupEngine) GetContainer(string) (*engine.Container, error) {
	return nil, errors.New("containerd is not available")
}
