package store

import (
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/models"
)

func openControlPlaneUpdateTest(t *testing.T) (db *DB, get func() *models.ControlPlaneDeployment) {
	t.Helper()
	db = &DB{}
	if err := db.Open(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.UpsertSystemControlPlane(&models.ControlPlaneDeployment{
		ControllerUUID: "cp-1", Name: "pot", ManifestYAML: "v1", Image: "v1", Generation: 1,
	}); err != nil {
		t.Fatal(err)
	}
	return db, func() *models.ControlPlaneDeployment {
		t.Helper()
		cp, _, err := db.GetSystemControlPlane()
		if err != nil {
			t.Fatal(err)
		}
		return cp
	}
}

func TestUpdateSystemControlPlaneStatus(t *testing.T) {
	db, get := openControlPlaneUpdateTest(t)
	update := func(cp *models.ControlPlaneDeployment, wantFound bool) {
		t.Helper()
		if found, err := db.UpdateSystemControlPlaneStatus(cp); err != nil || found != wantFound {
			t.Fatalf("update: found=%v err=%v", found, err)
		}
	}

	cp := get()
	cp.Image, cp.RuntimeState, cp.ObservedGeneration = "local/v1", "running", 1
	update(cp, true)
	if got := get(); got.Image != "local/v1" || got.RuntimeState != "running" || got.ObservedGeneration != 1 {
		t.Fatalf("status not stored: %+v", got)
	}

	if changed, err := db.ChangeSystemControlPlaneManifest(get(), "v2", "v2"); err != nil || !changed {
		t.Fatalf("change: changed=%v err=%v", changed, err)
	}
	cp.ContainerID = "cid"
	update(cp, true) // read before the change
	if got := get(); got.ManifestYAML != "v2" || got.Image != "v2" || got.Generation != 2 || got.ObservedGeneration != 1 || got.ContainerID != "cid" {
		t.Fatalf("the change is lost or the status is not stored: %+v", got)
	}

	other := *cp
	other.ControllerUUID = "cp-0" // an earlier control plane
	update(&other, false)
	if err := db.DeleteSystemControlPlane(); err != nil {
		t.Fatal(err)
	}
	update(cp, false)
	if got := get(); got != nil {
		t.Fatalf("the control plane is back after a delete: %+v", got)
	}
}

func TestChangeSystemControlPlaneManifest(t *testing.T) {
	db, get := openControlPlaneUpdateTest(t)
	change := func(before *models.ControlPlaneDeployment, wantChanged bool) {
		t.Helper()
		if changed, err := db.ChangeSystemControlPlaneManifest(before, "changed", "changed"); err != nil || changed != wantChanged {
			t.Fatalf("change: changed=%v err=%v", changed, err)
		}
	}

	before := get()
	status := get()
	status.ContainerID, status.ObservedGeneration = "cid", 1
	if _, err := db.UpdateSystemControlPlaneStatus(status); err != nil {
		t.Fatal(err)
	}
	change(before, true)
	if got := get(); got.Generation != 2 || got.ContainerID != "cid" || got.ObservedGeneration != 1 {
		t.Fatalf("the change replaced the status: %+v", got)
	}

	// A deploy that came after the read stays, also when it has the same generation.
	before = get()
	deploy := get()
	deploy.ManifestYAML = "deployed"
	if found, err := db.DeploySystemControlPlane(deploy); err != nil || !found {
		t.Fatalf("deploy: found=%v err=%v", found, err)
	}
	change(before, false)
	if got := get(); got.ManifestYAML != "deployed" {
		t.Fatalf("manifest %q, want the deployed one", got.ManifestYAML)
	}

	before = get()
	if err := db.DeleteSystemControlPlane(); err != nil {
		t.Fatal(err)
	}
	change(before, false)
	if found, err := db.DeploySystemControlPlane(before); err != nil || found {
		t.Fatalf("deploy after a delete: found=%v err=%v", found, err)
	}
	if got := get(); got != nil {
		t.Fatalf("the control plane is back after a delete: %+v", got)
	}
}
