package fieldagent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/auth"
	"github.com/eclipse-iofog/edgelet/internal/config"
	"github.com/eclipse-iofog/edgelet/internal/constants"
	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/processmanager"
	"github.com/eclipse-iofog/edgelet/internal/serviceaccount"
	"github.com/eclipse-iofog/edgelet/internal/store"
	"github.com/eclipse-iofog/edgelet/internal/utils"
	"github.com/eclipse-iofog/edgelet/internal/volumemount"
	"github.com/eclipse-iofog/edgelet/internal/workloadmeta"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
)

// slowStopEngine runs one container of the old node. Stopping it, the slow part of a
// deprovision cleanup, takes until release is closed.
type slowStopEngine struct {
	engine.ContainerEngine
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	removed atomic.Bool
}

func newSlowStopEngine() *slowStopEngine {
	return &slowStopEngine{entered: make(chan struct{}), release: make(chan struct{})}
}

func (e *slowStopEngine) container() *engine.Container {
	if e.removed.Load() {
		return nil
	}
	return &engine.Container{ID: "cid-old", Image: "nats:latest", Labels: map[string]string{
		workloadmeta.LabelAppManagedBy:    workloadmeta.ManagedByValue,
		workloadmeta.LabelMicroserviceUID: "ms-old",
		workloadmeta.LabelNodeUID:         "agent-old",
	}}
}

func (e *slowStopEngine) GetAllContainers() ([]engine.Container, error) {
	if c := e.container(); c != nil {
		return []engine.Container{*c}, nil
	}
	return nil, nil
}

func (e *slowStopEngine) GetContainer(string) (*engine.Container, error) { return e.container(), nil }
func (e *slowStopEngine) GetContainerByID(string) (*engine.Container, error) {
	return e.container(), nil
}

func (e *slowStopEngine) GetContainerSandboxID(string) (string, error) { return "", nil }

func (e *slowStopEngine) StopContainer(string) error {
	e.once.Do(func() { close(e.entered) })
	<-e.release
	return nil
}

func (e *slowStopEngine) RemoveContainer(string, bool) error {
	e.removed.Store(true)
	return nil
}

func (e *slowStopEngine) PruneContainers(context.Context) (*engine.ContainerPruneReport, error) {
	return &engine.ContainerPruneReport{}, nil
}

// provisionRequests counts provisioning keys that reached the test controller.
var provisionRequests atomic.Int32

func reprovisionTestController(t *testing.T) *httptest.Server {
	t.Helper()
	privateKey := testProvisionPrivateKeyBase64(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply := map[string]any{}
		switch {
		case strings.HasSuffix(r.URL.Path, "/agent/provision"):
			provisionRequests.Add(1)
			reply = map[string]any{"uuid": "agent-new", "privateKey": privateKey, "namespace": "default"}
		case strings.HasSuffix(r.URL.Path, "/agent/registries"):
			reply["registries"] = []any{}
		case strings.HasSuffix(r.URL.Path, "/agent/models"):
			reply["models"] = []any{}
		case strings.HasSuffix(r.URL.Path, "/agent/volumeMounts"):
			reply["volumeMounts"] = []any{map[string]any{
				"uuid": "vm-new", "name": "nats-config", "version": 1, "type": "configMap",
				"data": map[string]any{"server.conf": "cG9ydDogNDIyMg=="},
			}}
		case strings.HasSuffix(r.URL.Path, "/agent/microservices"):
			reply["microservices"] = []any{map[string]any{"uuid": "ms-new", "imageId": "nats:latest"}}
		}
		_ = json.NewEncoder(w).Encode(reply)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newReprovisionTestAgent(t *testing.T, eng engine.ContainerEngine) *FieldAgent {
	t.Helper()
	dir, _, _ := openDeprovisionVolumeDB(t)
	provisionRequests.Store(0)
	srv := reprovisionTestController(t)

	prevDir, prevYAML, prevBackup, prevSnap := utils.ConfigDir, utils.ConfigYAMLPath, utils.BackupConfigYAMLPath, utils.SNAPCommon
	utils.SNAPCommon = dir
	utils.ConfigDir = dir + string(os.PathSeparator)
	utils.ConfigYAMLPath = filepath.Join(dir, "config.yaml")
	utils.BackupConfigYAMLPath = filepath.Join(dir, "config-bck.yaml")
	if err := config.LoadConfig(utils.ConfigYAMLPath); err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	cfg := config.GetInstance()
	prevURL, prevEngine, prevUUID, prevDisk := cfg.ControllerURL, cfg.ContainerEngine, cfg.IOFogUUID, cfg.DiskDirectory
	cfg.ControllerURL = srv.URL
	cfg.ContainerEngine = constants.EngineDocker
	cfg.IOFogUUID = "agent-old"
	cfg.DiskDirectory = dir
	auth.GetJWTManager().Reset()
	auth.GetLocalTokenManager().Reset()

	processmanager.ConfigureEngineForTest(eng)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		processmanager.ResetProcessManagerEngineForTest()
		cfg.ControllerURL, cfg.ContainerEngine, cfg.IOFogUUID, cfg.DiskDirectory = prevURL, prevEngine, prevUUID, prevDisk
		cfg.PrivateKey = ""
		utils.ConfigDir, utils.ConfigYAMLPath, utils.BackupConfigYAMLPath, utils.SNAPCommon = prevDir, prevYAML, prevBackup, prevSnap
		auth.GetJWTManager().Reset()
		auth.GetLocalTokenManager().Reset()
		_ = volumemount.GetInstance().Clear()
	})

	client := &APIClient{baseURL: srv.URL, httpClient: srv.Client(), jwtManager: auth.GetJWTManager()}
	fa := &FieldAgent{
		config:             cfg,
		state:              NewState(),
		apiClient:          client,
		orchestrator:       NewOrchestrator(client),
		processManager:     processmanager.GetInstance(),
		containerConfigMap: map[string]string{},
		ctx:                ctx,
	}
	fa.state.SetControllerStatus(models.ControllerStatusOK)
	fa.state.SetControllerVerified(true)
	return fa
}

func TestProvisionDuringDeprovisionCleanupKeepsNewState(t *testing.T) {
	eng := newSlowStopEngine()
	fa := newReprovisionTestAgent(t, eng)

	cleaned := make(chan struct{})
	fa.onConfigsUpdate = func([]string) error { close(cleaned); return nil }

	if err := fa.DeprovisionWithOptions(true, DeprovisionScopeAll, false); err != nil {
		t.Fatalf("deprovision: %v", err)
	}
	<-eng.entered

	provisioned := make(chan error, 1)
	go func() { provisioned <- fa.Provision("key") }()
	select {
	case err := <-provisioned:
		t.Errorf("provision did not wait for the cleanup (err %v)", err)
		provisioned <- err
	case <-time.After(300 * time.Millisecond):
	}
	close(eng.release)
	if err := <-provisioned; err != nil {
		t.Fatalf("provision: %v", err)
	}
	<-cleaned

	if volumemount.GetInstance().GetVolumeMountByName("nats-config") == nil {
		t.Error("volume mount of the new provisioning was removed by the old cleanup")
	}
	path, err := volumemount.GetInstance().ResolveHostPath("ms-new", "nats-config/server.conf", true, nil, "")
	if err != nil {
		t.Errorf("resolve server.conf: %v", err)
	} else if _, err := os.Stat(path); err != nil {
		t.Errorf("server.conf of the new provisioning is missing: %v", err)
	}
	stored, err := loadControllerMicroservicesFromStore()
	if err != nil || len(stored) != 1 {
		t.Errorf("stored microservices = %d (err %v), want the new one", len(stored), err)
	}
}

// addOldNodeState creates what a cleanup must remove.
func addOldNodeState(t *testing.T, fa *FieldAgent) {
	t.Helper()
	volumemount.GetInstance().ProcessVolumeMountChanges([]any{map[string]any{
		"uuid": "vm-old", "name": "old-secret", "version": float64(1), "type": "secret",
		"data": map[string]any{"key": "b2xk"},
	}})
	if volumemount.GetInstance().GetVolumeMountByName("old-secret") == nil {
		t.Fatal("old volume mount was not created")
	}
	if err := saveControllerMicroservicesToStore([]*models.Microservice{models.NewMicroservice("ms-old", "nats:latest")}); err != nil {
		t.Fatalf("save old microservice: %v", err)
	}
	upsertLocalWorkload(t, store.GetInstance(), "local-old")
	writeVolumeMarker(t, filepath.Join(fa.config.DiskDirectory, "volumes", "data", "ms-old", "x"))
}

func requireOldNodeStateGone(t *testing.T, fa *FieldAgent, eng *slowStopEngine) {
	t.Helper()
	if !eng.removed.Load() {
		t.Error("old container was not removed")
	}
	if volumemount.GetInstance().GetVolumeMountByName("old-secret") != nil {
		t.Error("old volume mount was not removed")
	}
	if stored, err := loadControllerMicroservicesFromStore(); err != nil || len(stored) != 0 {
		t.Errorf("stored microservices = %d (err %v), want none", len(stored), err)
	}
	if locals, err := store.GetInstance().ListLocalWorkloads(); err != nil || len(locals) != 0 {
		t.Errorf("local workloads = %d (err %v), want none", len(locals), err)
	}
	requireMarkerKept(t, filepath.Join(fa.config.DiskDirectory, "volumes", "data", "ms-old", "x"))
	requireMarkerGone(t, fa.pendingDeprovisionPath())
}

// waitProvisioningIdle returns when no cleanup holds the provisioning lock.
func waitProvisioningIdle(t *testing.T, fa *FieldAgent) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if fa.provisioningMu.TryLock() {
			fa.provisioningMu.Unlock()
			return
		}
	}
	t.Fatal("the deprovision cleanup did not end")
}

func TestDeprovisionCleansUpAndRemovesRecord(t *testing.T) {
	eng := newSlowStopEngine()
	fa := newReprovisionTestAgent(t, eng)
	addOldNodeState(t, fa)

	if err := fa.DeprovisionWithOptions(true, DeprovisionScopeAll, false); err != nil {
		t.Fatalf("deprovision: %v", err)
	}
	<-eng.entered
	requireMarkerKept(t, fa.pendingDeprovisionPath())
	if err := fa.DeprovisionWithOptions(true, DeprovisionScopeAll, false); err == nil || !strings.Contains(err.Error(), "not provisioned") {
		t.Errorf("second deprovision during the cleanup: err = %v, want not provisioned", err)
	}
	close(eng.release)
	waitProvisioningIdle(t, fa)
	requireOldNodeStateGone(t, fa, eng)
}

func TestProvisionGivesUpOnLongCleanupWithoutUsingKey(t *testing.T) {
	previous := provisioningLockTimeout
	provisioningLockTimeout = 200 * time.Millisecond
	t.Cleanup(func() { provisioningLockTimeout = previous })

	eng := newSlowStopEngine()
	fa := newReprovisionTestAgent(t, eng)
	if err := fa.DeprovisionWithOptions(true, DeprovisionScopeAll, false); err != nil {
		t.Fatalf("deprovision: %v", err)
	}
	<-eng.entered

	err := fa.Provision("key")
	if !errors.Is(err, ErrProvisioningBusy) || !strings.Contains(err.Error(), "cleanup of the previous deprovision") {
		t.Errorf("provision: err = %v, want ErrProvisioningBusy about the cleanup", err)
	}
	if n := provisionRequests.Load(); n != 0 {
		t.Errorf("the key reached the controller %d times", n)
	}

	close(eng.release)
	waitProvisioningIdle(t, fa)
	if err := fa.Provision("key"); err != nil {
		t.Errorf("provision after the cleanup: %v", err)
	}
}

func TestDaemonStopDuringCleanupIsFinishedAtNextStart(t *testing.T) {
	eng := newSlowStopEngine()
	fa := newReprovisionTestAgent(t, eng)
	addOldNodeState(t, fa)
	if err := fa.DeprovisionWithOptions(true, DeprovisionScopeAll, false); err != nil {
		t.Fatalf("deprovision: %v", err)
	}
	<-eng.entered

	provisioned := make(chan error, 1)
	go func() { provisioned <- fa.Provision("key") }()
	fa.PrepareStop()
	if err := <-provisioned; !errors.Is(err, ErrProvisioningBusy) {
		t.Errorf("provision at daemon stop: err = %v, want ErrProvisioningBusy", err)
	}
	close(eng.release)
	waitProvisioningIdle(t, fa)
	requireMarkerKept(t, fa.pendingDeprovisionPath())
	if err := fa.Provision("key"); !errors.Is(err, ErrProvisioningBusy) {
		t.Errorf("provision after the interrupted cleanup: err = %v, want ErrProvisioningBusy", err)
	}
	requireMarkerKept(t, fa.pendingDeprovisionPath())

	// Next start: the old container is still there and the engine comes up later.
	eng.removed.Store(false)
	upsertLocalWorkload(t, store.GetInstance(), "local-old")
	next := &FieldAgent{config: fa.config, state: NewState(), ctx: context.Background()}
	next.state.SetControllerStatus(models.ControllerStatusNotProvisioned)
	next.config.IOFogUUID = "agent-old" // the stop can also come before the config is cleared
	next.resumeDeprovisionCleanup()
	if next.config.IOFogUUID != "" {
		t.Error("node identity still configured after the resumed deprovision")
	}
	if locals, err := store.GetInstance().ListLocalWorkloads(); err != nil || len(locals) != 0 {
		t.Errorf("local workloads = %d (err %v) before the engine is up, want none", len(locals), err)
	}
	previous := provisioningLockTimeout
	provisioningLockTimeout = 200 * time.Millisecond
	t.Cleanup(func() { provisioningLockTimeout = previous })
	if err := next.Provision("key"); !errors.Is(err, ErrProvisioningBusy) || !strings.Contains(err.Error(), "container engine") {
		t.Errorf("provision before the engine is up: err = %v, want ErrProvisioningBusy about the engine", err)
	}
	requireMarkerKept(t, next.pendingDeprovisionPath())

	configsUpdated := make(chan struct{}, 1)
	next.SetProcessManager(processmanager.GetInstance())
	next.SetOnConfigsUpdate(func([]string) error { configsUpdated <- struct{}{}; return nil })
	waitProvisioningIdle(t, next)
	requireOldNodeStateGone(t, next, eng)
}

func TestDeprovisionCleansUpWhenTokenRotationFails(t *testing.T) {
	eng := newSlowStopEngine()
	close(eng.release)
	fa := newReprovisionTestAgent(t, eng)
	addOldNodeState(t, fa)
	// The token file cannot be written where a directory has its name.
	tokenPath := filepath.Join(utils.GetConfigDir(), "edgelet-api")
	if err := os.RemoveAll(tokenPath); err != nil {
		t.Fatal(err)
	}
	writeVolumeMarker(t, filepath.Join(tokenPath, "x"))

	if err := fa.DeprovisionWithOptions(true, DeprovisionScopeAll, false); err == nil {
		t.Error("deprovision did not report the failed token rotation")
	}
	if !fa.NotProvisioned() {
		t.Error("agent still counts as provisioned")
	}
	waitProvisioningIdle(t, fa)
	requireOldNodeStateGone(t, fa, eng)
}

func TestPendingDeprovisionIsIgnoredOnProvisionedNode(t *testing.T) {
	eng := newSlowStopEngine()
	close(eng.release)
	fa := newReprovisionTestAgent(t, eng)
	addOldNodeState(t, fa)
	if err := fa.writePendingDeprovision(pendingDeprovision{IOFogUUID: "agent-old", PurgeVolumes: true}); err != nil {
		t.Fatal(err)
	}

	fa.resumeDeprovisionCleanup()
	waitProvisioningIdle(t, fa)

	requireMarkerGone(t, fa.pendingDeprovisionPath())
	if eng.removed.Load() || volumemount.GetInstance().GetVolumeMountByName("old-secret") == nil {
		t.Error("a provisioned node was cleaned")
	}
}

// Provisioning the same node again replaces its key. Running microservices need a token with the
// new key before Edgelet asks the Controller for the lists.
func TestProvisionAgainRenewsTokensBeforeLoadingData(t *testing.T) {
	fa := newReprovisionTestAgent(t, newSlowStopEngine())
	cfg := config.GetInstance()
	cfg.IOFogUUID = "agent-new"
	oldKey := testProvisionPrivateKeyBase64(t)
	if err := store.GetInstance().UpsertAgentPrivateKey(oldKey); err != nil {
		t.Fatal(err)
	}
	cfg.PrivateKey = oldKey
	auth.GetJWTManager().Reset()

	running := []*models.Microservice{models.NewMicroservice("ms-running", "router:latest")}
	fa.setLatestMicroservices(running)
	tokens := serviceaccount.GetInstance()
	if err := tokens.ReconcileManagedMicroservices(running); err != nil {
		t.Fatal(err)
	}
	readToken := func() string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(tokens.ProjectionDir("ms-running"), "token"))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	oldToken := readToken()

	checked := false
	fa.loadInitialControllerDataHook = func(bool) {
		checked = true
		if _, err := auth.ValidateEdgeletAPIJWT(oldToken); err == nil {
			t.Error("the token with the old key is still valid")
		}
		if _, err := auth.ValidateEdgeletAPIJWT(readToken()); err != nil {
			t.Errorf("the token on disk is not valid after provisioning: %v", err)
		}
	}
	if err := fa.Provision("key"); err != nil {
		t.Fatal(err)
	}
	if !checked {
		t.Fatal("Provision did not load the initial data")
	}
}

// Versions up to v1.1.5 stored the list without service accounts.
func TestStoredListKeepsPermissionsOfActiveTokens(t *testing.T) {
	fa := newReprovisionTestAgent(t, newSlowStopEngine())
	key := testProvisionPrivateKeyBase64(t)
	if err := store.GetInstance().UpsertAgentPrivateKey(key); err != nil {
		t.Fatal(err)
	}
	config.GetInstance().PrivateKey = key
	auth.GetJWTManager().Reset()

	ms := models.NewMicroservice("ms-running", "router:latest")
	if err := saveControllerMicroservicesToStore([]*models.Microservice{ms}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetInstance().Conn().Exec(`UPDATE controller_microservices SET service_account = NULL`); err != nil {
		t.Fatal(err)
	}
	ms.ServiceAccount = &models.ServiceAccount{Name: "router", Rules: []models.ServiceAccountRule{{
		APIGroups: []string{"edgelet.iofog.org/v1"}, Resources: []string{"microservices/config/self"}, Verbs: []string{"get"},
	}}}
	if err := serviceaccount.GetInstance().ReconcileManagedMicroservices([]*models.Microservice{ms}); err != nil {
		t.Fatal(err)
	}

	loaded, err := fa.loadMicroservices(true)
	if err != nil || len(loaded) != 1 {
		t.Fatalf("loaded %d microservices, error %v", len(loaded), err)
	}
	if sa := loaded[0].ServiceAccount; sa == nil || len(sa.Rules) != 1 {
		t.Fatalf("service account after loading the stored list = %+v", sa)
	}

	// The Controller took the service account away, and Edgelet stopped before it renewed the token.
	ms.ServiceAccount = nil
	if err := saveControllerMicroservicesToStore([]*models.Microservice{ms}); err != nil {
		t.Fatal(err)
	}
	loaded, err = fa.loadMicroservices(true)
	if err != nil || len(loaded) != 1 {
		t.Fatalf("loaded %d microservices, error %v", len(loaded), err)
	}
	if sa := loaded[0].ServiceAccount; sa == nil || len(sa.Rules) != 0 {
		t.Fatalf("removed permissions came back: %+v", sa)
	}
}
