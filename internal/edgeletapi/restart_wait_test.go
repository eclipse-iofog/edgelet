package edgeletapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/edgeletapi/handlers"
	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/processmanager"
	"github.com/eclipse-iofog/edgelet/internal/store"
)

// The server's write timeout must not cut the answer of a command that waited longer.
func TestMicroserviceCommandAnswersAfterWriteTimeout(t *testing.T) {
	const writeTimeout = 100 * time.Millisecond
	db := store.GetInstance()
	if err := db.Open(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.UpsertLocalWorkload(&models.LocalDeployedMicroservice{LocalUUID: "ms-wait", MicroserviceName: "wait", ManifestYAML: "kind: Microservice", DesiredState: "running"}); err != nil {
		t.Fatal(err)
	}
	h := handlers.NewEdgeletAPIHandler()
	srv := httptest.NewUnstartedServer(accessLoggingMiddleware(h.HandleMicroservices))
	srv.Config.WriteTimeout = writeTimeout
	srv.Start()
	defer srv.Close()

	for _, command := range []string{"start", "restart"} {
		unlock, err := processmanager.GetInstance().LockReplacement("ms-wait")
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		time.AfterFunc(4*writeTimeout, unlock)
		resp, err := http.Post(srv.URL+"/v1/ms/ms-wait/"+command, "application/json", nil)
		if err != nil {
			t.Fatalf("%s: no answer: %v", command, err)
		}
		_ = resp.Body.Close()
		// There is no engine in this test, so the command itself fails.
		if resp.StatusCode != http.StatusBadRequest || time.Since(start) < 4*writeTimeout {
			t.Errorf("%s: status %d after %s", command, resp.StatusCode, time.Since(start))
		}
	}
}
