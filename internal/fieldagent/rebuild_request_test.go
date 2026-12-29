package fieldagent

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/auth"
	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/processmanager"
	"github.com/eclipse-iofog/edgelet/internal/store"
	"github.com/eclipse-iofog/edgelet/internal/workloadmeta"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
)

const (
	rebuildTestUUID  = "ms-rebuild"
	rebuildTestImage = "registry.example/app:v1"
)

// rebuildController answers as the Controller does: a list holds a rebuild request once.
type rebuildController struct {
	mu      sync.Mutex
	config  string
	rebuild bool
	// hold, when set, delays the answer that holds a rebuild request.
	hold func()
}

func (c *rebuildController) requestRebuild(config string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.config, c.rebuild = config, true
}

func (c *rebuildController) setConfig(config string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.config = config
}

func (c *rebuildController) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	c.mu.Lock()
	answer := fmt.Sprintf(`{"microservices":[{"uuid":%q,"imageId":%q,"registryId":5,"config":%q,"rebuild":%v}]}`,
		rebuildTestUUID, rebuildTestImage, c.config, c.rebuild)
	hold := c.hold
	if !c.rebuild {
		hold = nil
	}
	c.rebuild = false
	c.mu.Unlock()
	if hold != nil {
		hold()
	}
	_, _ = w.Write([]byte(answer))
}

// rebuildEngine runs one container. A pull waits for the test. Like the real engines, it
// does not see that the config of the microservice differs from that of the container.
type rebuildEngine struct {
	controllerRegisterTestEngine
	mu      sync.Mutex
	running bool
	created []string // the config at each create
	pulling chan struct{}
	release chan struct{}
}

func (e *rebuildEngine) GetContainer(uuid string) (*engine.Container, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.running || uuid != rebuildTestUUID {
		return nil, nil
	}
	return &engine.Container{ID: "cid", Image: rebuildTestImage, State: engine.ContainerStateRunning,
		Labels: map[string]string{workloadmeta.LabelMicroserviceUID: rebuildTestUUID}}, nil
}

func (e *rebuildEngine) GetContainerByID(string) (*engine.Container, error) {
	return e.GetContainer(rebuildTestUUID)
}

func (e *rebuildEngine) GetContainerStatus(string, string) (*models.MicroserviceStatus, error) {
	return &models.MicroserviceStatus{Status: models.MicroserviceStateRunning, ContainerID: "cid"}, nil
}

func (e *rebuildEngine) AreMicroserviceAndContainerEqual(string, *models.Microservice, *models.Registry) bool {
	return true
}

func (e *rebuildEngine) PullImage(_ string, _ *models.Registry, opts *engine.PullImageOptions) error {
	for _, step := range []chan struct{}{e.pulling, e.release} {
		select {
		case step <- struct{}{}: // the test receives
		case <-opts.Ctx.Done():
			return opts.Ctx.Err()
		}
	}
	return nil
}

func (e *rebuildEngine) RemoveContainer(string, bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.running = false
	return nil
}

func (e *rebuildEngine) CreateContainer(ms *models.Microservice, _ string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.running = true
	e.created = append(e.created, *ms.Config)
	return "cid", nil
}

func newRebuildTestAgent(t *testing.T) (*FieldAgent, *rebuildController) {
	t.Helper()
	fa, _ := setupControllerRegisterIntegrationTest(t, "cp-other", nil)
	if _, err := store.GetInstance().Conn().Exec("DELETE FROM system_control_plane"); err != nil {
		t.Fatal(err)
	}
	c := &rebuildController{config: "none"}
	srv := httptest.NewServer(c)
	t.Cleanup(srv.Close)
	fa.config.ControllerURL = srv.URL
	fa.apiClient = &APIClient{baseURL: srv.URL, httpClient: srv.Client(), jwtManager: auth.GetJWTManager()}
	disk := fa.config.DiskDirectory
	fa.config.DiskDirectory = t.TempDir()
	t.Cleanup(func() { fa.config.DiskDirectory = disk })
	fa.setRegistries([]*models.Registry{{ID: 5, URL: "registry.example"}})
	return fa, c
}

func storedRebuild(t *testing.T) bool {
	t.Helper()
	stored, err := store.GetInstance().LoadControllerMicroservices()
	if err != nil || len(stored) != 1 {
		t.Fatalf("stored microservices %v, %v", stored, err)
	}
	return stored[0].Rebuild
}

func TestSecondRebuildRequestDuringARebuild(t *testing.T) {
	fa, c := newRebuildTestAgent(t)
	frequency := fa.config.MonitorContainersStatusFreqSeconds
	fa.config.MonitorContainersStatusFreqSeconds = 1
	t.Cleanup(func() { fa.config.MonitorContainersStatusFreqSeconds = frequency })

	eng := &rebuildEngine{running: true, pulling: make(chan struct{}), release: make(chan struct{})}
	pm := processmanager.NewProcessManagerForHandlerTest(eng)
	fa.processManager = pm
	if err := pm.Start(eng, fa); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pm.Stop() })
	receive := func(step chan struct{}, what string) {
		t.Helper()
		select {
		case <-step:
		case <-time.After(30 * time.Second):
			t.Fatalf("no %s", what)
		}
	}

	c.requestRebuild("first")
	loadFromControllerForTest(t, fa)
	receive(eng.pulling, "first rebuild")

	c.requestRebuild("second")
	loadFromControllerForTest(t, fa)
	loadFromControllerForTest(t, fa) // a change of something else brings the next list
	if !storedRebuild(t) {
		t.Fatal("a restart of Edgelet would lose the second request")
	}
	receive(eng.release, "end of the first pull")

	receive(eng.pulling, "second rebuild")
	loadFromControllerForTest(t, fa) // must not repeat the request that is being done
	receive(eng.release, "end of the second pull")

	select {
	case <-eng.pulling:
		t.Fatal("a third rebuild started")
	case <-time.After(5 * time.Second):
	}
	eng.mu.Lock()
	defer eng.mu.Unlock()
	if want := []string{"first", "second"}; !slices.Equal(eng.created, want) {
		t.Fatalf("created with config %v, want %v", eng.created, want)
	}
	if storedRebuild(t) {
		t.Fatal("the next start of Edgelet would rebuild again")
	}
}

// Edgelet stopped before it did a stored request. The first list after the start has none.
func TestStoredRebuildRequestSurvivesTheNextList(t *testing.T) {
	fa, _ := newRebuildTestAgent(t)
	ms := models.NewMicroservice(rebuildTestUUID, rebuildTestImage)
	ms.Rebuild = true
	if err := store.GetInstance().SaveControllerMicroservices([]*models.Microservice{ms}); err != nil {
		t.Fatal(err)
	}
	if _, err := fa.loadMicroservices(true); err != nil {
		t.Fatal(err)
	}
	loadFromControllerForTest(t, fa)
	if !fa.FindLatestMicroserviceByUUID(rebuildTestUUID).Rebuild || !storedRebuild(t) {
		t.Fatal("the rebuild request is lost")
	}
}

func TestRebuildThatEndsWhileAListArrivesIsNotRepeated(t *testing.T) {
	fa, _ := newRebuildTestAgent(t)
	running := models.NewMicroservice(rebuildTestUUID, rebuildTestImage)
	running.Rebuild = true
	fa.replaceLatestMicroservices([]*models.Microservice{running})

	next := models.NewMicroservice(rebuildTestUUID, rebuildTestImage)
	list := []*models.Microservice{next}
	fa.keepRebuildRequests(list)
	if err := saveControllerMicroservicesToStore(list); err != nil {
		t.Fatal(err)
	}
	running.FinishRebuild()
	fa.replaceLatestMicroservices(list)
	if next.Rebuild || storedRebuild(t) {
		t.Fatal("the finished rebuild would run again")
	}
}

// After a reconnect, two workers can load the list at the same time. The answer that the
// Controller gave last must win, and it must not lose the request of the one before.
func TestRebuildRequestWithTwoLoadsAtOnce(t *testing.T) {
	fa, c := newRebuildTestAgent(t)
	requested, overtaken := make(chan struct{}), make(chan struct{})
	c.hold = func() {
		close(requested)
		select {
		case <-overtaken:
		case <-time.After(300 * time.Millisecond):
		}
	}
	c.requestRebuild("first")
	first := make(chan error, 1)
	go func() {
		_, err := fa.loadMicroservices(false)
		first <- err
	}()
	<-requested
	c.setConfig("second")
	loadFromControllerForTest(t, fa)
	close(overtaken)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	ms := fa.FindLatestMicroserviceByUUID(rebuildTestUUID)
	if *ms.Config != "second" || !ms.Rebuild || !storedRebuild(t) {
		t.Fatalf("config %q, rebuild %v, want the last config and the request", *ms.Config, ms.Rebuild)
	}
}
