package runtimeapi

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/processmanager"
)

func seedLocal(t *testing.T, f *Facade, uuid, name string) { seedLocalIn(t, f, "edgelet", uuid, name) }

func seedLocalIn(t *testing.T, f *Facade, app, uuid, name string) {
	t.Helper()
	item := &models.LocalDeployedMicroservice{
		LocalUUID:        uuid,
		ApplicationName:  app,
		MicroserviceName: name,
		ManifestYAML:     "apiVersion: edgelet.iofog.org/v1\nkind: Microservice\nmetadata:\n  name: " + name + "\nspec:\n  image: nginx:latest\n",
		ImageName:        "nginx:latest",
		DesiredState:     "running",
		Generation:       1,
	}
	if err := f.db.UpsertLocalWorkload(item); err != nil {
		t.Fatalf("seed %s: %v", name, err)
	}
}

func TestDeleteLocalDeploymentByNameOrID(t *testing.T) {
	f := NewFacade()
	if err := f.db.Open(t.TempDir()); err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = f.db.Close() })
	pm := &processmanager.ProcessManager{}
	_ = processmanager.GetInstance()
	t.Cleanup(processmanager.SetInstanceForTest(pm))

	seedLocal(t, f, "uuid-a", "app-a")
	seedLocal(t, f, "uuid-b", "app-b")

	// By name: the deployment goes, and its id is what reconcile is told about.
	if err := f.DeleteLocalDeployment("app-a"); err != nil {
		t.Fatalf("delete by name: %v", err)
	}
	if _, err := f.db.GetLocalWorkload("uuid-a"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("app-a should be gone, got %v", err)
	}
	if !pm.ReconcilePending("uuid-a") {
		t.Fatal("delete by name should mark the workload's id for reconcile")
	}
	// By id, as before.
	if err := f.DeleteLocalDeployment("uuid-b"); err != nil {
		t.Fatalf("delete by id: %v", err)
	}
	// Nothing by that id or name: not found, not a silent success.
	if err := f.DeleteLocalDeployment("no-such"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unknown deployment should be sql.ErrNoRows, got %v", err)
	}
}

func TestDeleteLocalDeploymentAmbiguousName(t *testing.T) {
	f := NewFacade()
	if err := f.db.Open(t.TempDir()); err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = f.db.Close() })
	pm := &processmanager.ProcessManager{}
	_ = processmanager.GetInstance()
	t.Cleanup(processmanager.SetInstanceForTest(pm))

	// Names are unique within an application: two applications can share one.
	seedLocalIn(t, f, "edgelet", "uuid-1", "twin")
	seedLocalIn(t, f, "other", "uuid-2", "twin")
	if err := f.DeleteLocalDeployment("twin"); err == nil || errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("an ambiguous name must be refused, got %v", err)
	}
	if _, err := f.db.GetLocalWorkload("uuid-1"); err != nil {
		t.Fatal("nothing should be deleted on an ambiguous name")
	}
}
