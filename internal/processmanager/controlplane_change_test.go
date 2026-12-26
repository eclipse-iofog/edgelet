package processmanager

import (
	"errors"
	"strings"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/store"
)

// The Controller can change its own microservice at any moment, also while Edgelet checks,
// restarts or replaces the controller container. The change must reach the container.
func TestControlPlaneChangeDuringOtherWork(t *testing.T) {
	const oldImage, newImage = "ghcr.io/datasance/controller:3.8.0-beta.0", "ghcr.io/datasance/controller:3.9.0"
	reconcile := func(pm *ProcessManager, _ *models.ControlPlaneDeployment) error {
		pm.reconcileControlPlane()
		return nil
	}
	restart := func(pm *ProcessManager, dep *models.ControlPlaneDeployment) error {
		return pm.RestartControlPlaneDeployment(dep, false)
	}
	apply := func(pm *ProcessManager, dep *models.ControlPlaneDeployment) error {
		return pm.SyncApplyControlPlaneDeployment(dep, nil)
	}
	for _, tt := range []struct {
		name       string
		work       func(*ProcessManager, *models.ControlPlaneDeployment) error
		onRemove   bool // the change arrives when the old container is gone, else before the work or during the status check
		beforeWork bool // the caller read the record before the change
		pending    bool // the work starts with a generation that is not applied yet
	}{
		{name: "status check", work: reconcile},
		{name: "reconcile replaces the container", work: reconcile, onRemove: true, pending: true},
		{name: "restart replaces the container", work: restart, onRemove: true},
		{name: "restart with an older record", work: restart, beforeWork: true},
		{name: "deploy replaces the container", work: apply, onRemove: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pm, eng, dep := newControlPlaneDeletePM(t, "cid-old")
			db := store.GetInstance()
			if tt.pending {
				dep.Generation = 2
				if err := db.UpsertSystemControlPlane(dep); err != nil {
					t.Fatal(err)
				}
			}
			var want int64
			change := func() {
				if want != 0 {
					return
				}
				cp, _, err := db.GetSystemControlPlane()
				if err != nil {
					t.Fatal(err)
				}
				changed, err := db.ChangeSystemControlPlaneManifest(cp, strings.Replace(cp.ManifestYAML, oldImage, newImage, 1), newImage)
				if err != nil || !changed {
					t.Fatalf("change: changed=%v err=%v", changed, err)
				}
				want = cp.Generation + 1
			}
			pm.getContainerStatusFn = func(_, _ string) (*models.MicroserviceStatus, error) {
				if !tt.onRemove {
					change()
				}
				return &models.MicroserviceStatus{Status: models.MicroserviceStateRunning}, nil
			}
			if tt.onRemove {
				eng.onRemove = change
			}
			if tt.beforeWork {
				change()
			}

			if err := tt.work(pm, dep); err != nil {
				t.Fatal(err)
			}
			requireControlPlaneChange(t, want, newImage)
			created := eng.created
			pm.reconcileControlPlane()
			cp := requireControlPlaneChange(t, want, newImage)
			if cp.ObservedGeneration != want {
				t.Errorf("observed generation %d, want %d", cp.ObservedGeneration, want)
			}
			wantCreated := created + 1
			if tt.beforeWork {
				wantCreated = created // the restart has applied it
			}
			if eng.created != wantCreated {
				t.Errorf("containers created: %d, then %d after the next pass, want %d", created, eng.created, wantCreated)
			}
			pm.reconcileControlPlane()
			if eng.created != wantCreated {
				t.Error("one more container was created without a change")
			}
		})
	}
}

// busyImageEngine cannot look up images for a while.
type busyImageEngine struct {
	*controlPlaneDeleteEngine
	err     error
	lookups int
}

func (e *busyImageEngine) FindLocalImage(string, string, bool) (bool, error) {
	e.lookups++
	return e.err == nil, e.err
}

// A container that could not be replaced must not count as the new generation.
func TestControlPlaneChangeIsTriedAgainAfterAnError(t *testing.T) {
	pm, base, dep := newControlPlaneDeletePM(t, "cid-old")
	eng := &busyImageEngine{controlPlaneDeleteEngine: base, err: errors.New("engine is busy")}
	pm.engine = eng
	pm.containerManager = NewContainerManager(eng, nil, "edgelet")
	pm.getContainerStatusFn = func(_, _ string) (*models.MicroserviceStatus, error) {
		return &models.MicroserviceStatus{Status: models.MicroserviceStateRunning}, nil
	}
	clearImagePullFailure(dep.ControllerUUID)
	t.Cleanup(func() { clearImagePullFailure(dep.ControllerUUID) })
	dep.Generation = 2
	if err := store.GetInstance().UpsertSystemControlPlane(dep); err != nil {
		t.Fatal(err)
	}

	for range 3 {
		pm.reconcileControlPlane()
	}
	cp, _, err := store.GetInstance().GetSystemControlPlane()
	if err != nil {
		t.Fatal(err)
	}
	if cp.ObservedGeneration != 1 || cp.RuntimeState != "running" || !strings.Contains(cp.LastError, "engine is busy") || base.created != 0 {
		t.Fatalf("after the error: observed=%d state=%q error=%q created=%d", cp.ObservedGeneration, cp.RuntimeState, cp.LastError, base.created)
	}
	if eng.lookups != 1 {
		t.Errorf("%d attempts without a delay", eng.lookups)
	}

	eng.err = nil
	clearImagePullFailure(dep.ControllerUUID) // the delay is over
	pm.reconcileControlPlane()
	cp, _, err = store.GetInstance().GetSystemControlPlane()
	if err != nil {
		t.Fatal(err)
	}
	if cp.ObservedGeneration != 2 || base.created != 1 {
		t.Fatalf("after the delay: observed=%d created=%d", cp.ObservedGeneration, base.created)
	}
}

func requireControlPlaneChange(t *testing.T, generation int64, image string) *models.ControlPlaneDeployment {
	t.Helper()
	cp, found, err := store.GetInstance().GetSystemControlPlane()
	if err != nil || !found {
		t.Fatalf("get control plane: found=%v err=%v", found, err)
	}
	if generation == 0 || cp.Generation != generation {
		t.Fatalf("generation %d, want %d", cp.Generation, generation)
	}
	if !strings.Contains(cp.ManifestYAML, image) || cp.Image != image {
		t.Fatalf("the change is lost: image %q, manifest:\n%s", cp.Image, cp.ManifestYAML)
	}
	return cp
}
