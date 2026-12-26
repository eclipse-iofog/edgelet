package store

import (
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/models"
)

func TestUpdateSystemControlPlane(t *testing.T) {
	db := &DB{}
	if err := db.Open(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	dep := func(uuid, image string) *models.ControlPlaneDeployment {
		return &models.ControlPlaneDeployment{ControllerUUID: uuid, Name: "pot", ManifestYAML: "kind: ControlPlane", Image: image}
	}
	update := func(d *models.ControlPlaneDeployment, wantFound bool, wantImage string) {
		t.Helper()
		found, err := db.UpdateSystemControlPlane(d)
		if err != nil || found != wantFound {
			t.Fatalf("update: found=%v err=%v", found, err)
		}
		got, exists, err := db.GetSystemControlPlane()
		if err != nil || exists != (wantImage != "") {
			t.Fatalf("get: found=%v err=%v", exists, err)
		}
		if exists && got.Image != wantImage {
			t.Fatalf("image = %q, want %q", got.Image, wantImage)
		}
	}

	if err := db.UpsertSystemControlPlane(dep("cp-1", "v1")); err != nil {
		t.Fatal(err)
	}
	update(dep("cp-1", "v2"), true, "v2")
	update(dep("cp-0", "v0"), false, "v2") // an earlier control plane
	if err := db.DeleteSystemControlPlane(); err != nil {
		t.Fatal(err)
	}
	update(dep("cp-1", "v3"), false, "")
}
