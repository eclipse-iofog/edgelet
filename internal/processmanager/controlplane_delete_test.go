package processmanager

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/statusreporter"
	"github.com/eclipse-iofog/edgelet/internal/store"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
	"github.com/eclipse-iofog/edgelet/internal/workloadmeta"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
)

// controlPlaneDeleteEngine keeps the controller containers of one node.
type controlPlaneDeleteEngine struct {
	lifecycleTestEngine
	mu         sync.Mutex
	uuid       string
	owners     map[string]string // container ID to microservice UUID, if not uuid
	containers []string
	created    int
	removeErr  error
	stuck      string        // container ID that cannot be removed
	onRemove   func()        // runs right after a container is gone
	pulling    chan struct{} // set: a pull reports here and then ends only with its context
}

func (e *controlPlaneDeleteEngine) list() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.containers...)
}

func (e *controlPlaneDeleteEngine) container(id string) *engine.Container {
	owner, role := e.uuid, workloadmeta.RoleController
	if other := e.owners[id]; other != "" {
		owner = other
	}
	if owner == "ms-other" {
		role = workloadmeta.RoleWorkload
	}
	return &engine.Container{ID: id, Labels: map[string]string{
		workloadmeta.LabelAppManagedBy:    workloadmeta.ManagedByValue,
		workloadmeta.LabelMicroserviceUID: owner,
		workloadmeta.LabelRole:            role,
	}}
}

func (e *controlPlaneDeleteEngine) GetAllContainers() ([]engine.Container, error) {
	var all []engine.Container
	for _, id := range e.list() {
		all = append(all, *e.container(id))
	}
	return all, nil
}

func (e *controlPlaneDeleteEngine) GetContainer(uuid string) (*engine.Container, error) {
	for _, id := range e.list() {
		if c := e.container(id); workloadmeta.MicroserviceUIDFromLabels(c.Labels) == uuid {
			return c, nil
		}
	}
	return nil, nil
}

func (e *controlPlaneDeleteEngine) GetContainerByID(id string) (*engine.Container, error) {
	for _, have := range e.list() {
		if have == id {
			return e.container(id), nil
		}
	}
	return nil, nil
}

func (e *controlPlaneDeleteEngine) PullImage(_ string, _ *models.Registry, opts *engine.PullImageOptions) error {
	if e.pulling == nil {
		return nil
	}
	e.pulling <- struct{}{}
	<-opts.Ctx.Done()
	return opts.Ctx.Err()
}

func (e *controlPlaneDeleteEngine) CreateContainer(*models.Microservice, string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.created++
	e.containers = append(e.containers, "cid-new")
	return "cid-new", nil
}

func (e *controlPlaneDeleteEngine) StartContainer(string) error { return nil }

func (e *controlPlaneDeleteEngine) RemoveContainer(id string, _ bool) error {
	if e.removeErr != nil {
		return e.removeErr
	}
	if id == e.stuck {
		return errors.New("container is busy")
	}
	e.mu.Lock()
	for i, have := range e.containers {
		if have == id {
			e.containers = append(e.containers[:i], e.containers[i+1:]...)
			break
		}
	}
	e.mu.Unlock()
	if e.onRemove != nil {
		e.onRemove()
	}
	return nil
}

func newControlPlaneDeletePM(t *testing.T, containers ...string) (*ProcessManager, *controlPlaneDeleteEngine, *models.ControlPlaneDeployment) {
	t.Helper()
	openControlPlaneVolumeTest(t)
	t.Cleanup(func() { statusreporter.GetInstance().ResetProcessManagerStatus() })
	eng := &controlPlaneDeleteEngine{uuid: "cp-delete", containers: containers}
	pm := &ProcessManager{
		logger:           logging.NewModuleLogger("test-process-manager"),
		engineName:       "edgelet",
		engine:           eng,
		containerManager: NewContainerManager(eng, nil, "edgelet"),
		ctx:              t.Context(),
	}
	dep := controlPlaneRestartTestDeployment(eng.uuid)
	dep.ContainerID = ""
	if len(containers) > 0 {
		dep.ContainerID = containers[0]
	}
	if err := store.GetInstance().UpsertSystemControlPlane(dep); err != nil {
		t.Fatal(err)
	}
	return pm, eng, dep
}

func requireControlPlaneGone(t *testing.T, eng *controlPlaneDeleteEngine) {
	t.Helper()
	if left := eng.list(); len(left) != 0 {
		t.Errorf("controller containers left: %v", left)
	}
	if _, found, err := store.GetInstance().GetSystemControlPlane(); err != nil || found {
		t.Errorf("control plane record: found=%v err=%v", found, err)
	}
}

// The exit of the container asks for a reconcile pass while the record is still there.
func TestDeleteControlPlane_ReconcileDuringDelete(t *testing.T) {
	pm, eng, _ := newControlPlaneDeletePM(t, "cid-old")
	eng.onRemove = pm.reconcileControlPlane
	if err := pm.DeleteControlPlane(); err != nil {
		t.Fatal(err)
	}
	pm.reconcileControlPlane()
	requireControlPlaneGone(t, eng)
	if eng.created != 0 {
		t.Errorf("%d controller containers were created", eng.created)
	}
}

func TestDeleteControlPlane_WhileControllerStarts(t *testing.T) {
	for name, command := range map[string]func(*ProcessManager, *models.ControlPlaneDeployment) error{
		"reconcile": func(pm *ProcessManager, _ *models.ControlPlaneDeployment) error {
			pm.reconcileControlPlane()
			return ErrControlPlaneRemoved
		},
		"apply": func(pm *ProcessManager, dep *models.ControlPlaneDeployment) error {
			return pm.SyncApplyControlPlaneDeployment(dep, nil)
		},
		"restart": func(pm *ProcessManager, dep *models.ControlPlaneDeployment) error {
			return pm.RestartControlPlaneDeployment(dep, true)
		},
	} {
		for _, containers := range [][]string{nil, {"cid-old"}} {
			if name == "reconcile" && containers != nil {
				continue // nothing to start
			}
			t.Run(name, func(t *testing.T) {
				pm, eng, dep := newControlPlaneDeletePM(t, containers...)
				if err := store.GetInstance().UpsertLocalRegistry(models.NewRegistry(1, "https://registry.example", false, "", "", "")); err != nil {
					t.Fatal(err)
				}
				dep.ManifestYAML = controlPlaneManifestWithRegistryYAML()
				if err := store.GetInstance().UpsertSystemControlPlane(dep); err != nil {
					t.Fatal(err)
				}
				eng.pulling = make(chan struct{}, 1)

				started := make(chan error, 1)
				go func() { started <- command(pm, dep) }()
				waitFor(t, eng.pulling, "the pull did not start")

				deleted := make(chan error, 1)
				go func() { deleted <- pm.DeleteControlPlane() }()
				if err := waitFor(t, deleted, "delete waits for the pull"); err != nil {
					t.Fatal(err)
				}
				if err := waitFor(t, started, "the pull goes on after the delete"); !errors.Is(err, ErrControlPlaneRemoved) {
					t.Errorf("command error = %v, want %v", err, ErrControlPlaneRemoved)
				}
				requireControlPlaneGone(t, eng)
				if eng.created != 0 {
					t.Errorf("%d controller containers were created", eng.created)
				}
			})
		}
	}
}

func waitFor[T any](t *testing.T, ch <-chan T, failure string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatal(failure)
		panic("unreachable")
	}
}

// A command that read the record before the delete must not start the controller after it.
func TestDeleteControlPlane_CommandAfterDelete(t *testing.T) {
	pm, eng, dep := newControlPlaneDeletePM(t, "cid-old")
	if err := pm.DeleteControlPlane(); err != nil {
		t.Fatal(err)
	}
	if err := pm.RestartControlPlaneDeployment(dep, false); !errors.Is(err, ErrControlPlaneRemoved) {
		t.Errorf("restart error = %v", err)
	}
	if err := pm.SyncApplyControlPlaneDeployment(dep, nil); !errors.Is(err, ErrControlPlaneRemoved) {
		t.Errorf("apply error = %v", err)
	}
	requireControlPlaneGone(t, eng)
}

// Earlier versions could leave controller containers behind that no record names.
func TestDeleteControlPlane_RemovesUntrackedControllers(t *testing.T) {
	for name, recordGone := range map[string]bool{"with a record": false, "without a record": true} {
		t.Run(name, func(t *testing.T) {
			pm, eng, _ := newControlPlaneDeletePM(t, "cid-1", "cid-2", "cid-older", "cid-ms")
			eng.owners = map[string]string{"cid-older": "cp-older", "cid-ms": "ms-other"}
			if recordGone {
				if err := store.GetInstance().DeleteSystemControlPlane(); err != nil {
					t.Fatal(err)
				}
			}
			if err := pm.DeleteControlPlane(); err != nil {
				t.Fatal(err)
			}
			if left := eng.list(); len(left) != 1 || left[0] != "cid-ms" {
				t.Errorf("containers left: %v, want only the microservice", left)
			}
			if err := pm.DeleteControlPlane(); !errors.Is(err, ErrControlPlaneNotFound) {
				t.Errorf("second delete error = %v", err)
			}
		})
	}
}

// One container that stays must not keep the others or their volumes.
func TestDeleteControlPlane_OneUntrackedControllerStays(t *testing.T) {
	pm, eng, dep := newControlPlaneDeletePM(t, "cid-tracked", "cid-a", "cid-b")
	eng.owners = map[string]string{"cid-a": "cp-a", "cid-b": "cp-b"}
	eng.stuck = "cid-a"
	disk := store.GetInstance().DiskDirectory()
	kept := map[string]bool{dep.ControllerUUID: true, "cp-a": true, "cp-b": false}
	markers := map[string]string{}
	for uuid := range kept {
		markers[uuid], _ = writeControlPlaneVolumeMarkers(t, disk, uuid)
	}
	if err := pm.DeleteControlPlane(); err == nil {
		t.Fatal("delete reported success")
	}
	if left := eng.list(); len(left) != 1 || left[0] != "cid-a" {
		t.Errorf("containers left: %v", left)
	}
	for uuid, want := range kept {
		if _, err := os.Stat(markers[uuid]); (err == nil) != want {
			t.Errorf("volume of %s: kept=%v, want %v", uuid, err == nil, want)
		}
	}
	eng.stuck = ""
	if err := pm.DeleteControlPlane(); err != nil {
		t.Fatal(err)
	}
	requireControlPlaneGone(t, eng)
}

// After a failed delete the deployment stays, and reconcile works as before.
func TestDeleteControlPlane_FailedDeleteKeepsDeployment(t *testing.T) {
	pm, eng, dep := newControlPlaneDeletePM(t, "cid-old")
	eng.removeErr = errors.New("container is busy")
	if err := pm.DeleteControlPlane(); !errors.Is(err, eng.removeErr) {
		t.Fatalf("delete error = %v", err)
	}
	if _, found, err := store.GetInstance().GetSystemControlPlane(); err != nil || !found {
		t.Fatalf("control plane record: found=%v err=%v", found, err)
	}
	if !pm.ReconcilePending(dep.ControllerUUID) {
		t.Error("no new pass was requested")
	}
	eng.containers = nil
	pm.reconcileControlPlane()
	if eng.created != 1 {
		t.Errorf("reconcile after the failed delete created %d containers", eng.created)
	}
}

func TestControlPlanePullContext(t *testing.T) {
	pm := &ProcessManager{}
	end := pm.requestControlPlaneRemoval()
	ctx, done := pm.controlPlanePullContext()
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Error("a pull starts during a delete")
	}
	done()
	end()
	ctx, done = pm.controlPlanePullContext()
	defer done()
	if ctx.Err() != nil {
		t.Error("a pull after a failed delete is canceled")
	}
}

func controlPlaneManifestWithRegistryYAML() string {
	return strings.Replace(minimalControlPlaneManifestYAML(), "  controller:\n", "  controller:\n    registry: 1\n", 1)
}
