package fieldagent

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// A change whose data could not be loaded must stay on the Controller for the next poll.
func TestProcessChanges_FailedLoadKeepsTheChange(t *testing.T) {
	for flag, path := range changePaths {
		t.Run(flag, func(t *testing.T) {
			fail := true
			fa := newModelsFieldAgent(t, func(w http.ResponseWriter, r *http.Request) {
				if fail && strings.HasSuffix(r.URL.Path, path) {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				_, _ = w.Write([]byte(emptyControllerLists))
			})
			fa.state.SetInitialization(false)
			if fa.processChanges(map[string]any{flag: true}) {
				t.Error("the change is cleared although the request failed")
			}
			fail = false
			if !fa.processChanges(map[string]any{flag: true}) {
				t.Error("the change is kept although the request succeeded")
			}
		})
	}
}

// The first poll after a start skips what a reconnect has just loaded, but not a change:
// it can be newer than that load, or the load can have failed.
func TestProcessChanges_FirstPollLoadsChanges(t *testing.T) {
	for flag, path := range changePaths {
		t.Run(flag, func(t *testing.T) {
			requests := 0
			fa := newModelsFieldAgent(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, path) {
					requests++
				}
				_, _ = w.Write([]byte(emptyControllerLists))
			})
			fa.state.SetInitialization(true)
			fa.reconnect.connectGeneration = 1
			fa.reconnect.lastReconcileGeneration = 1
			fa.reconnect.lastReconcileAt = time.Now()

			fa.processChanges(map[string]any{flag: false})
			if requests != 0 {
				t.Errorf("%d requests without a change", requests)
			}
			fa.processChanges(map[string]any{flag: true})
			if requests != 1 {
				t.Errorf("%d requests for a change, want 1", requests)
			}
		})
	}
}

const emptyControllerLists = `{"registries":[],"volumeMounts":[],"models":[],"knowledge":[],"runtimeClasses":[],"microservices":[]}`

var changePaths = map[string]string{
	"registries":            "/agent/registries",
	"volumeMounts":          "/agent/volumeMounts",
	"models":                "/agent/models",
	"knowledge":             "/agent/knowledge",
	"runtimeClasses":        "/agent/runtimeClasses",
	"microserviceConfig":    "/agent/microservices",
	"microserviceList":      "/agent/microservices",
	"microserviceModels":    "/agent/microservices",
	"microserviceKnowledge": "/agent/microservices",
}
