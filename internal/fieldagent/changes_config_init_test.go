package fieldagent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/auth"
	"github.com/eclipse-iofog/edgelet/internal/config"
	"github.com/eclipse-iofog/edgelet/internal/models"
)

// A config change reported while the agent is still initializing is fetched,
// not skipped: processChanges acknowledges what it was given, so a skipped
// change is deleted on the controller and never sent again.
func TestProcessChanges_ConfigChangeIsFetchedDuringInitialization(t *testing.T) {
	var configRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/agent/config") {
			configRequests.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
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
	fa.state.SetInitialization(true)

	// Applying the fetched config needs the config file and the supervisor, which
	// a unit test does not stand up; the question is only whether it is fetched.
	func() {
		defer func() { _ = recover() }()
		fa.processChanges(map[string]any{"config": true})
	}()

	if got := configRequests.Load(); got == 0 {
		t.Error("the agent never asked for its config, so the reported change was dropped")
	}
}
