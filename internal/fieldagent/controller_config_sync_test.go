package fieldagent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/auth"
)

// configController keeps the agent config and its change flag as the Controller does:
// a post replaces the values and leaves the flag, and the agent clears the flag.
type configController struct {
	mu          sync.Mutex
	config      map[string]any
	pending     bool
	failChanges bool
	postStatus  int // answer to a post when it is not 0
	posts       int
	gpsStatus   int // answer to a GPS post when it is not 0
	gpsPosts    int
}

func (c *configController) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	reply := map[string]any{}
	switch {
	case strings.HasSuffix(r.URL.Path, "/agent/provision"):
		reply = map[string]any{"uuid": "agent-1", "privateKey": provisionKeyForConfigTest, "namespace": "default"}
	case strings.HasSuffix(r.URL.Path, "/agent/microservices"):
		reply["microservices"] = []any{}
	case strings.HasSuffix(r.URL.Path, "/agent/config/changes") && r.Method == http.MethodGet:
		if c.failChanges {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		reply = map[string]any{"config": c.pending, "lastUpdated": "2026-01-01T00:00:00Z"}
	case strings.HasSuffix(r.URL.Path, "/agent/config/changes"):
		c.pending = false
	case strings.HasSuffix(r.URL.Path, "/agent/config/gps"):
		c.gpsPosts++
		if c.gpsStatus != 0 {
			http.Error(w, "refused", c.gpsStatus)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&c.config)
	case strings.HasSuffix(r.URL.Path, "/agent/config") && r.Method == http.MethodGet:
		reply = c.config
	case strings.HasSuffix(r.URL.Path, "/agent/config"):
		c.posts++
		if c.postStatus != 0 {
			http.Error(w, "refused", c.postStatus)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		for k, v := range body {
			c.config[k] = v
		}
	}
	_ = json.NewEncoder(w).Encode(reply)
}

func (c *configController) statusFrequency() any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.config["statusFrequency"]
}

var provisionKeyForConfigTest string

// newConfigSyncAgent returns a provisioned agent as after a start: the first poll is
// still to come. Its local status frequency is 10.
func newConfigSyncAgent(t *testing.T, onController int, pending bool) (*FieldAgent, *configController) {
	t.Helper()
	fa := newReprovisionTestAgent(t, newSlowStopEngine())
	provisionKeyForConfigTest = testProvisionPrivateKeyBase64(t)
	ctl := &configController{config: map[string]any{"statusFrequency": onController, "timeZone": nil}, pending: pending}
	srv := httptest.NewServer(ctl)
	t.Cleanup(srv.Close)

	cfg := fa.config
	prevKey, prevStatus, prevZone := cfg.PrivateKey, cfg.StatusFrequency, cfg.TimeZone
	t.Cleanup(func() { cfg.PrivateKey, cfg.StatusFrequency, cfg.TimeZone = prevKey, prevStatus, prevZone })
	cfg.ControllerURL = srv.URL
	cfg.IOFogUUID = "agent-1"
	cfg.PrivateKey = provisionKeyForConfigTest
	cfg.StatusFrequency = 10
	cfg.TimeZone = "Europe/Berlin"
	auth.GetJWTManager().Reset()
	fa.setAPIClient(&APIClient{baseURL: srv.URL, httpClient: srv.Client(), jwtManager: auth.GetJWTManager()})
	fa.state.SetInitialization(true)
	return fa, ctl
}

func pollChanges(t *testing.T, fa *FieldAgent) {
	t.Helper()
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	fa.changesWorkerTick(timer)
}

func requireStatusFrequency(t *testing.T, fa *FieldAgent, ctl *configController, want int) {
	t.Helper()
	if fa.config.StatusFrequency != want {
		t.Errorf("local status frequency = %d, want %d", fa.config.StatusFrequency, want)
	}
	got, err := json.Marshal(ctl.statusFrequency())
	if err != nil {
		t.Fatal(err)
	}
	if wantJSON, _ := json.Marshal(want); string(got) != string(wantJSON) {
		t.Errorf("status frequency on the controller = %s, want %d", got, want)
	}
}

func TestStartKeepsConfigChangedOnController(t *testing.T) {
	fa, ctl := newConfigSyncAgent(t, 33, true)
	if err := fa.controllerReconcile(); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	pollChanges(t, fa)
	requireStatusFrequency(t, fa, ctl, 33)
	if fa.config.TimeZone != "Europe/Berlin" {
		t.Errorf("time zone = %q after null from the controller", fa.config.TimeZone)
	}
	if ctl.pending {
		t.Error("the change flag was not cleared")
	}

	// Later local changes are posted again.
	fa.config.StatusFrequency = 12
	if err := fa.postFogConfig(); err != nil {
		t.Fatalf("post: %v", err)
	}
	requireStatusFrequency(t, fa, ctl, 12)
}

func TestStartPostsLocalConfigWithoutControllerChange(t *testing.T) {
	fa, ctl := newConfigSyncAgent(t, 33, false)
	if err := fa.controllerReconcile(); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	pollChanges(t, fa)
	requireStatusFrequency(t, fa, ctl, 10)
}

func TestPostFogConfigNeedsTheChangeFlag(t *testing.T) {
	fa, ctl := newConfigSyncAgent(t, 33, true)
	ctl.failChanges = true
	if err := fa.postFogConfig(); err == nil {
		t.Error("post without knowing the change flag returned no error")
	}
	if ctl.posts != 0 {
		t.Errorf("config posts = %d, want 0", ctl.posts)
	}
}

func TestProvisionAsSameAgentKeepsConfigChangedOnController(t *testing.T) {
	fa, ctl := newConfigSyncAgent(t, 33, true)
	if err := fa.Provision("key"); err != nil {
		t.Fatalf("provision: %v", err)
	}
	pollChanges(t, fa)
	requireStatusFrequency(t, fa, ctl, 33)
}

// The Controller has only defaults for a node that never connected, so the values of
// the node win, whichever comes first: the poll or the post of the provisioning.
func TestFirstProvisionPostsLocalConfig(t *testing.T) {
	for _, pollFirst := range []bool{false, true} {
		fa, ctl := newConfigSyncAgent(t, 33, true)
		fa.config.IOFogUUID = ""
		if pollFirst {
			fa.loadInitialControllerDataHook = func(bool) { pollChanges(t, fa) }
		}
		if err := fa.Provision("key"); err != nil {
			t.Fatalf("provision: %v", err)
		}
		pollChanges(t, fa)
		requireStatusFrequency(t, fa, ctl, 10)
	}
}

func TestFirstLocalConfigIsPostedAgainAfterAFailure(t *testing.T) {
	fa, ctl := newConfigSyncAgent(t, 33, true)
	fa.config.IOFogUUID = ""
	ctl.postStatus = http.StatusForbidden
	if err := fa.Provision("key"); err != nil {
		t.Fatalf("provision: %v", err)
	}
	// The same key again, now as the same agent.
	if err := fa.Provision("key"); err != nil {
		t.Fatalf("second provision: %v", err)
	}
	pollChanges(t, fa)
	if !ctl.pending || !fa.state.IsInitialization() {
		t.Error("the change flags were cleared before the local config was posted")
	}
	ctl.postStatus = 0
	pollChanges(t, fa)
	requireStatusFrequency(t, fa, ctl, 10)
}

func TestRejectedFirstLocalConfigDoesNotBlockChanges(t *testing.T) {
	fa, ctl := newConfigSyncAgent(t, 33, true)
	fa.config.IOFogUUID = ""
	ctl.postStatus = http.StatusBadRequest
	if err := fa.Provision("key"); err != nil {
		t.Fatalf("provision: %v", err)
	}
	pollChanges(t, fa)
	if ctl.pending || fa.state.IsInitialization() {
		t.Error("a rejected post keeps the change flags and the initialization")
	}
	if fa.config.StatusFrequency != 10 {
		t.Errorf("local status frequency = %d, want 10", fa.config.StatusFrequency)
	}

	// The next change on the Controller is applied.
	ctl.mu.Lock()
	ctl.config["statusFrequency"], ctl.pending = 44, true
	ctl.mu.Unlock()
	pollChanges(t, fa)
	requireStatusFrequency(t, fa, ctl, 44)
}
