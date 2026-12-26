package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/store"
)

func TestHandleMicroservices_LifecycleSelectorErrors(t *testing.T) {
	handler := setupModelAPI(t)
	for uuid, application := range map[string]string{"ms-shop": "shop", "ms-blog": "blog"} {
		if err := store.GetInstance().UpsertLocalWorkload(&models.LocalDeployedMicroservice{
			LocalUUID: uuid, ApplicationName: application, MicroserviceName: "web",
			ManifestYAML: "kind: Microservice", DesiredState: "running", RuntimeState: "running",
		}); err != nil {
			t.Fatalf("seed %s: %v", uuid, err)
		}
	}

	for _, call := range []struct{ method, action string }{
		{http.MethodDelete, ""},
		{http.MethodPost, "/start"},
		{http.MethodPost, "/stop"},
		{http.MethodPost, "/restart"},
		{http.MethodPost, "/kill"},
	} {
		for id, want := range map[string]struct {
			status int
			text   string
		}{
			"nothing": {http.StatusNotFound, "microservice not found"},
			"web":     {http.StatusBadRequest, "ms-blog, ms-shop"},
		} {
			rec := httptest.NewRecorder()
			handler.HandleMicroservices(rec, httptest.NewRequest(call.method, "/v1/ms/"+id+call.action, nil))
			if rec.Code != want.status || !strings.Contains(rec.Body.String(), want.text) {
				t.Errorf("%s %s%s = %d %s, want %d with %q", call.method, id, call.action, rec.Code, rec.Body, want.status, want.text)
			}
		}
	}
}
