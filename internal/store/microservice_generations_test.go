package store

import (
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/models"
)

// The list reloaded at start keeps each microservice's generations, so a rebuild
// flag saved with it can be judged done or due (cluster, 2026-10-19).
func TestControllerMicroservicesKeepTheirGenerations(t *testing.T) {
	db := &DB{}
	if err := db.Open(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	a := models.NewMicroservice("a", "nginx:latest")
	a.Rebuild, a.Generation, a.RebuildGeneration = true, 6, 5
	b := models.NewMicroservice("b", "redis:latest") // a Controller that sends none
	if err := db.SaveControllerMicroservices([]*models.Microservice{a, b}); err != nil {
		t.Fatal(err)
	}
	got, err := db.LoadControllerMicroservices()
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]*models.Microservice{}
	for _, ms := range got {
		by[ms.MicroserviceUUID] = ms
	}
	if ms := by["a"]; ms == nil || !ms.Rebuild || ms.Generation != 6 || ms.RebuildGeneration != 5 {
		t.Fatalf("a reloaded as %+v, want rebuild with generation 6, rebuild generation 5", ms)
	}
	if ms := by["b"]; ms == nil || ms.Generation != 0 || ms.RebuildGeneration != 0 {
		t.Fatalf("b reloaded with generations it never had: %+v", ms)
	}
	// A later list without a: its generations go with it.
	if err := db.SaveControllerMicroservices([]*models.Microservice{b}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.Conn().QueryRow(`SELECT COUNT(*) FROM microservice_generations`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d generation rows left after a left the list (%v)", n, err)
	}
}
