package fieldagent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/auth"
	"github.com/eclipse-iofog/edgelet/internal/config"
	"github.com/eclipse-iofog/edgelet/internal/models"
)

// A change the controller reports must be acted on even inside the
// initialization dedup window. Skipping the reload there also acknowledges the
// change -- processChanges returns true, the caller PATCHes config/changes and
// the controller deletes the ChangeTracking row -- so the node stays out of date
// with nothing to retry until an unrelated change creates a new row.
func TestProcessChanges_MicroserviceListIsNotSwallowedByInitDedup(t *testing.T) {
	var listRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/agent/microservices") {
			listRequests.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"microservices":[]}`))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)

	cfg := config.GetInstance()
	cfg.IOFogUUID = "agent-1"

	fa := &FieldAgent{
		config: cfg,
		state:  NewState(),
		ctx:    context.Background(),
		apiClient: &APIClient{
			baseURL:    server.URL,
			httpClient: server.Client(),
			jwtManager: auth.GetJWTManager(),
		},
	}
	fa.state.SetControllerStatus(models.ControllerStatusOK)
	fa.state.SetControllerVerified(true)

	// The state a node is in for two minutes after it reconnects: still
	// initializing, with the reconnect reconcile already done for this
	// generation, which is what shouldSkipInitReload() looks for.
	fa.state.SetInitialization(true)
	fa.reconnect.connectGeneration = 1
	fa.reconnect.lastReconcileGeneration = 1
	fa.reconnect.lastReconcileAt = time.Now()
	if !fa.shouldSkipInitReload() {
		t.Fatal("test setup is wrong: the dedup window is not active")
	}

	// What is under test is the branch decision: does a reported change make the
	// agent go and ask? Everything after the fetch -- the service-account token
	// projections in particular -- needs the SQLite store, which a unit test does
	// not stand up, so the pipeline panics past that point and the panic is
	// recovered here deliberately rather than papered over with a bigger fixture.
	func() {
		defer func() { _ = recover() }()
		fa.processChanges(map[string]any{"microserviceList": true})
	}()

	if got := listRequests.Load(); got == 0 {
		t.Error("the agent never asked the controller for its microservice list, " +
			"so the reported change was dropped")
	}
}

// The dedup itself must still work: an initialization cycle with no change flag
// set does not reload, which is the reason the window exists.
func TestProcessChanges_InitWithNoFlagsStillDedups(t *testing.T) {
	var listRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/agent/microservices") {
			listRequests.Add(1)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)

	cfg := config.GetInstance()
	cfg.IOFogUUID = "agent-1"

	fa := &FieldAgent{
		config: cfg,
		state:  NewState(),
		ctx:    context.Background(),
		apiClient: &APIClient{
			baseURL:    server.URL,
			httpClient: server.Client(),
			jwtManager: auth.GetJWTManager(),
		},
	}
	fa.state.SetControllerStatus(models.ControllerStatusOK)
	fa.state.SetControllerVerified(true)
	fa.state.SetInitialization(true)
	fa.reconnect.connectGeneration = 1
	fa.reconnect.lastReconcileGeneration = 1
	fa.reconnect.lastReconcileAt = time.Now()

	fa.processChanges(map[string]any{})

	if got := listRequests.Load(); got != 0 {
		t.Errorf("the initialization reload was not deduplicated: %d list requests", got)
	}
}
