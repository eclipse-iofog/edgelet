package fieldagent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/auth"
	"github.com/eclipse-iofog/edgelet/internal/config"
	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/processmanager"
	"github.com/eclipse-iofog/edgelet/internal/store"
	"github.com/eclipse-iofog/edgelet/internal/workloadmeta"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
)

func setupControllerRegisterIntegrationTest(t *testing.T, uuid string, registerHandler http.HandlerFunc) (*FieldAgent, *atomic.Int32) {
	t.Helper()
	openFieldAgentTestDB(t)

	var registerCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/agent/controller/register") {
			registerCalls.Add(1)
			if registerHandler != nil {
				registerHandler(w, r)
				return
			}
			_, _ = w.Write([]byte(`{"uuid":"` + uuid + `"}`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	eng := &controllerRegisterTestEngine{
		containerID:      "cid-reg",
		microserviceUUID: uuid,
	}
	processmanager.ConfigureEngineForTest(eng)
	t.Cleanup(processmanager.ResetProcessManagerEngineForTest)

	if err := store.GetInstance().UpsertSystemControlPlane(minimalControlPlaneForReconcileTest(uuid)); err != nil {
		t.Fatalf("upsert control plane: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	cfg := config.GetInstance()
	origURL := cfg.ControllerURL
	cfg.ControllerURL = srv.URL
	t.Cleanup(func() { cfg.ControllerURL = origURL })

	fa := &FieldAgent{
		config:         cfg,
		state:          NewState(),
		ctx:            ctx,
		processManager: processmanager.GetInstance(),
	}
	fa.state.SetControllerStatus(models.ControllerStatusOK)
	fa.state.SetControllerVerified(true)
	fa.apiClient = &APIClient{
		baseURL:    srv.URL,
		httpClient: srv.Client(),
		jwtManager: auth.GetJWTManager(),
	}

	return fa, &registerCalls
}

func TestSyncControllerRegister_SkipsWhenRegistered(t *testing.T) {
	fa, calls := setupControllerRegisterIntegrationTest(t, "cp-reg-skip", nil)

	if fa.SyncControllerRegister() {
		t.Fatal("registered again although nothing changed")
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("expected no register call, got %d", got)
	}
}

// deployControllerForTest stores what a deploy with another image leaves behind.
func deployControllerForTest(t *testing.T, uuid, image string) {
	t.Helper()
	cp := minimalControlPlaneForReconcileTest(uuid)
	cp.ManifestYAML = strings.Replace(cp.ManifestYAML, cp.Image, image, 1)
	cp.Image = image
	cp.Generation, cp.ObservedGeneration = 2, 2
	if _, err := store.GetInstance().DeploySystemControlPlane(cp); err != nil {
		t.Fatal(err)
	}
}

// controllerForTest answers as a Controller does, with the image that it has stored.
type controllerForTest struct {
	uuid        string
	image       atomic.Value // string
	refuse      atomic.Value // func(body string) (status int, message string)
	duringFetch atomic.Value // func()
	rebuild     atomic.Bool
	bodies      chan string
}

func newControllerForTest(t *testing.T, uuid, image string) (*FieldAgent, *controllerForTest) {
	t.Helper()
	fa, _ := setupControllerRegisterIntegrationTest(t, uuid, nil)
	if err := store.GetInstance().EnsureDefaultLocalRegistries(); err != nil {
		t.Fatal(err)
	}
	c := &controllerForTest{uuid: uuid, bodies: make(chan string, 10)}
	c.image.Store(image)
	srv := httptest.NewServer(c)
	t.Cleanup(srv.Close)
	fa.config.ControllerURL = srv.URL
	fa.apiClient = &APIClient{baseURL: srv.URL, httpClient: srv.Client(), jwtManager: auth.GetJWTManager()}
	return fa, c
}

func (c *controllerForTest) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasSuffix(r.URL.Path, "/agent/microservices"):
		image := c.image.Load()
		if f, ok := c.duringFetch.Load().(func()); ok && f != nil {
			f()
		}
		_, _ = fmt.Fprintf(w, `{"microservices":[{"uuid":%q,"imageId":%q,"registryId":2,"isController":true,"rebuild":%v}]}`, c.uuid, image, c.rebuild.Swap(false))
	case strings.HasSuffix(r.URL.Path, "/agent/controller/register"):
		body, _ := io.ReadAll(r.Body)
		c.bodies <- string(body)
		if refuse, ok := c.refuse.Load().(func(string) (int, string)); ok && refuse != nil {
			status, message := refuse(string(body))
			if status == 0 {
				panic(http.ErrAbortHandler) // the client gets EOF
			}
			if status != http.StatusOK {
				w.WriteHeader(status)
				_, _ = fmt.Fprintf(w, `{"name":"ValidationError","message":%q}`, message)
				return
			}
		}
		type image struct{ ContainerImage string }
		var req struct{ Images []image }
		_ = json.Unmarshal(body, &req)
		c.image.Store(req.Images[0].ContainerImage)
		_, _ = fmt.Fprintf(w, `{"uuid":%q}`, c.uuid)
	default:
		http.NotFound(w, r)
	}
}

func requireControllerImage(t *testing.T, want string, generation int64, registered bool) {
	t.Helper()
	cp, found, err := store.GetInstance().GetSystemControlPlane()
	if err != nil || !found {
		t.Fatalf("get control plane: found=%v err=%v", found, err)
	}
	doc, err := models.ParseControlPlaneManifest(cp.ManifestYAML)
	if err != nil {
		t.Fatal(err)
	}
	if got := doc.ManifestControllerImage(); got != want || cp.Generation != generation || cp.ControllerRegistered != registered {
		t.Fatalf("image %q generation %d registered %v, want %q %d %v",
			got, cp.Generation, cp.ControllerRegistered, want, generation, registered)
	}
}

func loadFromControllerForTest(t *testing.T, fa *FieldAgent) {
	t.Helper()
	if _, err := fa.loadMicroservices(false); err != nil {
		t.Fatal(err)
	}
}

const (
	oldControllerImage = "ghcr.io/datasance/controller:3.8.0-beta.0"
	newControllerImage = "ghcr.io/datasance/controller:3.8.0-beta.1"
)

func TestDeployedControllerImageStaysUntilRegistered(t *testing.T) {
	const uuid = "cp-reg-later"
	fa, c := newControllerForTest(t, uuid, oldControllerImage)
	loadFromControllerForTest(t, fa)
	deployControllerForTest(t, uuid, newControllerImage)

	// The new controller is still starting.
	c.refuse.Store(func(string) (int, string) { return 0, "" })
	if fa.SyncControllerRegister() {
		t.Fatal("registered although the connection was closed")
	}
	loadFromControllerForTest(t, fa)
	requireControllerImage(t, newControllerImage, 2, false)

	c.refuse.Store(func(string) (int, string) { return http.StatusOK, "" })
	if !fa.SyncControllerRegister() {
		t.Fatal("not registered at the second attempt")
	}
	loadFromControllerForTest(t, fa)
	requireControllerImage(t, newControllerImage, 2, true)

	// A change that is made on the Controller still reaches the node.
	const changed = "ghcr.io/datasance/controller:3.8.0-beta.2"
	c.image.Store(changed)
	loadFromControllerForTest(t, fa)
	requireControllerImage(t, changed, 3, true)
}

func TestRestartBeforeNextListKeepsDeployedController(t *testing.T) {
	const uuid = "cp-reg-restart"
	fa, _ := newControllerForTest(t, uuid, oldControllerImage)
	loadFromControllerForTest(t, fa) // stores the list with the old image
	deployControllerForTest(t, uuid, newControllerImage)
	if !fa.SyncControllerRegister() {
		t.Fatal("not registered")
	}
	if _, err := fa.loadMicroservices(true); err != nil {
		t.Fatal(err)
	}
	requireControllerImage(t, newControllerImage, 2, true)
}

func TestListFromBeforeRegistrationKeepsDeployedController(t *testing.T) {
	const uuid = "cp-reg-during-fetch"
	fa, c := newControllerForTest(t, uuid, oldControllerImage)
	deployControllerForTest(t, uuid, newControllerImage)
	c.duringFetch.Store(func() { fa.SyncControllerRegister() })
	loadFromControllerForTest(t, fa)
	requireControllerImage(t, newControllerImage, 2, true)
}

// Controller v3.9.6 and earlier refuse the ports that the controller itself has.
func TestSyncControllerRegister_WithoutPortsOnEarlierController(t *testing.T) {
	refusePorts := func(body string) (int, string) {
		if strings.Contains(body, `"ports"`) {
			return http.StatusBadRequest, "Port '51121' is not available"
		}
		return http.StatusOK, ""
	}
	t.Run("known to the Controller", func(t *testing.T) {
		const uuid = "cp-reg-ports"
		fa, c := newControllerForTest(t, uuid, oldControllerImage)
		c.refuse.Store(refusePorts)
		loadFromControllerForTest(t, fa)
		deployControllerForTest(t, uuid, newControllerImage)
		if !fa.SyncControllerRegister() || len(c.bodies) != 2 {
			t.Fatalf("not registered at the second request, requests=%d", len(c.bodies))
		}
		loadFromControllerForTest(t, fa)
		requireControllerImage(t, newControllerImage, 2, true)
	})
	t.Run("not known yet", func(t *testing.T) {
		const uuid = "cp-reg-ports-new"
		fa, c := newControllerForTest(t, uuid, "")
		c.refuse.Store(refusePorts)
		deployControllerForTest(t, uuid, newControllerImage)
		if fa.SyncControllerRegister() || len(c.bodies) != 1 {
			t.Fatalf("a port of another microservice must stay an error, requests=%d", len(c.bodies))
		}
		requireControllerImage(t, newControllerImage, 2, false)
	})
}

func TestSyncControllerRegister_NewDeployDuringRequest(t *testing.T) {
	const uuid = "cp-reg-overtaken"
	const newer = "ghcr.io/datasance/controller:3.8.0-beta.2"
	fa, c := newControllerForTest(t, uuid, oldControllerImage)
	deployControllerForTest(t, uuid, newControllerImage)
	c.refuse.Store(func(string) (int, string) {
		deployControllerForTest(t, uuid, newer)
		return http.StatusOK, ""
	})
	if fa.SyncControllerRegister() {
		t.Fatal("the newer deploy counts as registered")
	}
	loadFromControllerForTest(t, fa)
	requireControllerImage(t, newer, 2, false)
}

// A Controller rebuild request reaches the node, except the one that follows a registration:
// when the microservice is created, and in v3.9.6 and earlier also when it is updated.
func TestRebuildRequestAfterRegistration(t *testing.T) {
	for _, tt := range []struct {
		name           string
		known, earlier bool
		wantGeneration int64
	}{
		{"created", false, false, 2},
		{"updated", true, false, 3},
		{"updated by an earlier Controller", true, true, 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const uuid = "cp-reg-rebuild"
			fa, c := newControllerForTest(t, uuid, oldControllerImage)
			if tt.known {
				loadFromControllerForTest(t, fa)
			}
			c.refuse.Store(func(body string) (int, string) {
				if tt.earlier && strings.Contains(body, `"ports"`) {
					return http.StatusBadRequest, "Port '51121' is not available"
				}
				return http.StatusOK, ""
			})
			deployControllerForTest(t, uuid, newControllerImage)
			if !fa.SyncControllerRegister() {
				t.Fatal("not registered")
			}
			c.rebuild.Store(true)
			loadFromControllerForTest(t, fa)
			requireControllerImage(t, newControllerImage, tt.wantGeneration, true)

			c.rebuild.Store(true)
			loadFromControllerForTest(t, fa)
			requireControllerImage(t, newControllerImage, tt.wantGeneration+1, true)
		})
	}
}

// A failed deploy leaves the container with the image from before.
func TestFailedDeployIsNotRegistered(t *testing.T) {
	const uuid = "cp-reg-failed"
	fa, c := newControllerForTest(t, uuid, oldControllerImage)
	deployControllerForTest(t, uuid, newControllerImage)
	cp, _, err := store.GetInstance().GetSystemControlPlane()
	if err != nil {
		t.Fatal(err)
	}
	cp.Generation++
	if _, err := store.GetInstance().DeploySystemControlPlane(cp); err != nil {
		t.Fatal(err)
	}
	if fa.SyncControllerRegister() || len(c.bodies) != 0 {
		t.Fatalf("registered an image that does not run, requests=%d", len(c.bodies))
	}
}

func TestDeprovisionForgetsRegistration(t *testing.T) {
	requireForgotten := func(t *testing.T, fa *FieldAgent) {
		t.Helper()
		cp, _, err := store.GetInstance().GetSystemControlPlane()
		if err != nil {
			t.Fatal(err)
		}
		if cp.ControllerRegistered || cp.InitialRebuildSkipped {
			t.Fatalf("registered %v, rebuild skipped %v after a deprovision", cp.ControllerRegistered, cp.InitialRebuildSkipped)
		}
		if !fa.SyncControllerRegister() {
			t.Fatal("not registered again after a provision")
		}
	}
	t.Run("during a controller restart", func(t *testing.T) {
		const uuid = "cp-deprov-restart"
		fa, _ := newControllerForTest(t, uuid, oldControllerImage)
		db := store.GetInstance()
		if _, err := db.MarkSystemControlPlaneRebuildSkipped(uuid); err != nil {
			t.Fatal(err)
		}
		read, _, err := db.GetSystemControlPlane()
		if err != nil {
			t.Fatal(err)
		}
		fa.resetControllerRegistration()
		if err := db.UpsertSystemControlPlane(read); err != nil { // the restart ends
			t.Fatal(err)
		}
		requireForgotten(t, fa)
	})
	t.Run("during a request", func(t *testing.T) {
		const uuid = "cp-deprov-request"
		fa, c := newControllerForTest(t, uuid, oldControllerImage)
		deployControllerForTest(t, uuid, newControllerImage)
		var once sync.Once
		c.refuse.Store(func(string) (int, string) {
			once.Do(fa.resetControllerRegistration)
			return http.StatusOK, ""
		})
		if fa.SyncControllerRegister() {
			t.Fatal("a request from before the deprovision counts")
		}
		requireForgotten(t, fa)
	})
}

type controllerRegisterTestEngine struct {
	containerID      string
	microserviceUUID string
}

func (e *controllerRegisterTestEngine) Init(engine.EngineConfig) error { return nil }
func (e *controllerRegisterTestEngine) Close() error                   { return nil }

func (e *controllerRegisterTestEngine) GetContainer(msUUID string) (*engine.Container, error) {
	if strings.TrimSpace(msUUID) == strings.TrimSpace(e.microserviceUUID) && e.containerID != "" {
		return &engine.Container{
			ID: e.containerID,
			Labels: map[string]string{
				workloadmeta.LabelMicroserviceUID: e.microserviceUUID,
			},
		}, nil
	}
	return nil, nil
}

func (e *controllerRegisterTestEngine) GetContainerByID(string) (*engine.Container, error) {
	return nil, nil
}
func (e *controllerRegisterTestEngine) GetContainerSandboxID(string) (string, error) { return "", nil }
func (e *controllerRegisterTestEngine) GetRunningContainers() ([]engine.Container, error) {
	return nil, nil
}
func (e *controllerRegisterTestEngine) GetAllContainers() ([]engine.Container, error) {
	return nil, nil
}
func (e *controllerRegisterTestEngine) CreateContainer(*models.Microservice, string) (string, error) {
	return "", nil
}
func (e *controllerRegisterTestEngine) StartContainer(string) error { return nil }
func (e *controllerRegisterTestEngine) StopContainer(string) error  { return nil }
func (e *controllerRegisterTestEngine) KillContainer(string) error  { return nil }
func (e *controllerRegisterTestEngine) RemoveContainer(string, bool) error {
	return nil
}
func (e *controllerRegisterTestEngine) PullImage(string, *models.Registry, *engine.PullImageOptions) error {
	return nil
}
func (e *controllerRegisterTestEngine) FindLocalImage(string, string, bool) (bool, error) {
	return true, nil
}
func (e *controllerRegisterTestEngine) RemoveImage(string) error { return nil }
func (e *controllerRegisterTestEngine) PruneImages() error       { return nil }
func (e *controllerRegisterTestEngine) ListImages(context.Context) ([]engine.ImageInfo, error) {
	return nil, nil
}
func (e *controllerRegisterTestEngine) LoadImageFromPath(context.Context, string) ([]engine.LoadedImage, error) {
	return nil, nil
}
func (e *controllerRegisterTestEngine) DeleteImage(context.Context, string) error { return nil }
func (e *controllerRegisterTestEngine) PruneDangling(context.Context) (*engine.ImagePruneReport, error) {
	return nil, nil
}
func (e *controllerRegisterTestEngine) PruneContainers(context.Context) (*engine.ContainerPruneReport, error) {
	return nil, nil
}
func (e *controllerRegisterTestEngine) PruneVolumes(context.Context) (*engine.VolumePruneReport, error) {
	return nil, nil
}
func (e *controllerRegisterTestEngine) RemoveNamedVolume(context.Context, string) error { return nil }
func (e *controllerRegisterTestEngine) GetContainerStatus(string, string) (*models.MicroserviceStatus, error) {
	return nil, nil
}
func (e *controllerRegisterTestEngine) GetContainerStats(string) (*engine.ContainerStats, error) {
	return nil, nil
}
func (e *controllerRegisterTestEngine) GetContainerIPAddress(string) (string, error) { return "", nil }
func (e *controllerRegisterTestEngine) GetContainerStartedAt(string) (int64, error)  { return 0, nil }
func (e *controllerRegisterTestEngine) InspectContainerRaw(string) (map[string]any, error) {
	return nil, nil
}
func (e *controllerRegisterTestEngine) TailContainerLogs(string, string, string, engine.LogTailHandler, *engine.TailConfig) error {
	return nil
}
func (e *controllerRegisterTestEngine) AreMicroserviceAndContainerEqual(string, *models.Microservice, *models.Registry) bool {
	return false
}
func (e *controllerRegisterTestEngine) EnsureNetwork(string) error { return nil }
func (e *controllerRegisterTestEngine) CreateExecSession(string, string, []string, bool) (string, error) {
	return "", nil
}
func (e *controllerRegisterTestEngine) StartExecSession(string, io.Reader, io.Writer, io.Writer) error {
	return nil
}
func (e *controllerRegisterTestEngine) GetExecSessionStatus(string) (bool, error)  { return false, nil }
func (e *controllerRegisterTestEngine) GetExecSessionExitCode(string) (int, error) { return 0, nil }
func (e *controllerRegisterTestEngine) ResizeExecSession(string, uint32, uint32) error {
	return nil
}
func (e *controllerRegisterTestEngine) StopExecSession(string) error { return nil }
func (e *controllerRegisterTestEngine) GetContainerMicroserviceUUID(engine.Container) string {
	return e.microserviceUUID
}
func (e *controllerRegisterTestEngine) GetContainerName(engine.Container) string { return "controller" }

var _ engine.ContainerEngine = (*controllerRegisterTestEngine)(nil)
