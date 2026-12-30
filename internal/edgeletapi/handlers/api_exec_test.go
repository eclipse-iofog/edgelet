package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/containerexec"
	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/processmanager"
	"github.com/eclipse-iofog/edgelet/internal/store"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
	"github.com/gorilla/websocket"
)

type execAPITestEngine struct {
	container  *engine.Container
	running    atomic.Bool
	stopCalls  []string
	stopMu     sync.Mutex
	startDelay time.Duration
	neverReady bool
	sweepCalls atomic.Int32
	command    func(stdin io.Reader, stdout, stderr io.Writer) error // replaces the default process
	exitCode   int
	lastTTY    atomic.Bool
}

func (e *execAPITestEngine) Init(_ engine.EngineConfig) error { return nil }
func (e *execAPITestEngine) Close() error                     { return nil }
func (e *execAPITestEngine) GetContainer(msUUID string) (*engine.Container, error) {
	if e.container != nil {
		return e.container, nil
	}
	return nil, errors.New("container not found")
}
func (e *execAPITestEngine) GetContainerByID(id string) (*engine.Container, error) {
	if e.container != nil && e.container.ID == id {
		return e.container, nil
	}
	return e.container, nil
}
func (e *execAPITestEngine) GetContainerSandboxID(_ string) (string, error) { return "", nil }
func (e *execAPITestEngine) GetRunningContainers() ([]engine.Container, error) {
	return nil, nil
}
func (e *execAPITestEngine) GetAllContainers() ([]engine.Container, error) { return nil, nil }
func (e *execAPITestEngine) CreateContainer(_ *models.Microservice, _ string) (string, error) {
	return "", errors.New("not implemented")
}
func (e *execAPITestEngine) StartContainer(_ string) error          { return nil }
func (e *execAPITestEngine) StopContainer(_ string) error           { return nil }
func (e *execAPITestEngine) KillContainer(_ string) error           { return nil }
func (e *execAPITestEngine) RemoveContainer(_ string, _ bool) error { return nil }
func (e *execAPITestEngine) PullImage(_ string, _ *models.Registry, _ *engine.PullImageOptions) error {
	return errors.New("not implemented")
}
func (e *execAPITestEngine) FindLocalImage(_, _ string, _ bool) (bool, error) { return false, nil }
func (e *execAPITestEngine) RemoveImage(_ string) error                       { return nil }
func (e *execAPITestEngine) PruneImages() error                               { return nil }
func (e *execAPITestEngine) GetContainerStatus(_, _ string) (*models.MicroserviceStatus, error) {
	return nil, errors.New("not implemented")
}
func (e *execAPITestEngine) GetContainerStats(_ string) (*engine.ContainerStats, error) {
	return nil, errors.New("not implemented")
}
func (e *execAPITestEngine) GetContainerIPAddress(_ string) (string, error) { return "", nil }
func (e *execAPITestEngine) GetContainerStartedAt(_ string) (int64, error)  { return 0, nil }
func (e *execAPITestEngine) TailContainerLogs(_, _, _ string, _ engine.LogTailHandler, _ *engine.TailConfig) error {
	return errors.New("not implemented")
}
func (e *execAPITestEngine) AreMicroserviceAndContainerEqual(_ string, _ *models.Microservice, _ *models.Registry) bool {
	return false
}
func (e *execAPITestEngine) EnsureNetwork(_ string) error { return nil }
func (e *execAPITestEngine) CreateExecSession(_ string, runtimeExecID string, _ []string, tty bool) (string, error) {
	e.lastTTY.Store(tty)
	if runtimeExecID == "" {
		return "", errors.New("runtime exec id required")
	}
	return runtimeExecID, nil
}
func (e *execAPITestEngine) StartExecSession(_ string, stdin io.Reader, stdout, stderr io.Writer) error {
	if e.command != nil {
		return e.command(stdin, stdout, stderr)
	}
	if e.startDelay > 0 {
		time.Sleep(e.startDelay)
	}
	if !e.neverReady {
		e.running.Store(true)
	}
	if stdin != nil {
		buf := make([]byte, 1024)
		for {
			if _, err := stdin.Read(buf); err != nil {
				break
			}
		}
	}
	e.running.Store(false)
	return nil
}
func (e *execAPITestEngine) GetExecSessionStatus(_ string) (bool, error) {
	return e.running.Load(), nil
}
func (e *execAPITestEngine) GetExecSessionExitCode(_ string) (int, error) { return e.exitCode, nil }
func (e *execAPITestEngine) ResizeExecSession(_ string, _, _ uint32) error {
	return nil
}
func (e *execAPITestEngine) StopExecSession(runtimeExecID string) error {
	e.stopMu.Lock()
	e.stopCalls = append(e.stopCalls, runtimeExecID)
	e.stopMu.Unlock()
	e.running.Store(false)
	return nil
}
func (e *execAPITestEngine) GetContainerMicroserviceUUID(_ engine.Container) string { return "" }
func (e *execAPITestEngine) GetContainerName(_ engine.Container) string             { return "" }
func (e *execAPITestEngine) ListImages(_ context.Context) ([]engine.ImageInfo, error) {
	return nil, errors.New("not implemented")
}
func (e *execAPITestEngine) LoadImageFromPath(_ context.Context, _ string) ([]engine.LoadedImage, error) {
	return nil, errors.New("not implemented")
}
func (e *execAPITestEngine) DeleteImage(_ context.Context, _ string) error {
	return errors.New("not implemented")
}
func (e *execAPITestEngine) PruneDangling(_ context.Context) (*engine.ImagePruneReport, error) {
	return nil, errors.New("not implemented")
}
func (e *execAPITestEngine) PruneContainers(_ context.Context) (*engine.ContainerPruneReport, error) {
	return nil, errors.New("not implemented")
}
func (e *execAPITestEngine) PruneVolumes(_ context.Context) (*engine.VolumePruneReport, error) {
	return nil, errors.New("not implemented")
}
func (e *execAPITestEngine) RemoveNamedVolume(_ context.Context, _ string) error { return nil }
func (e *execAPITestEngine) InspectContainerRaw(_ string) (map[string]any, error) {
	return nil, errors.New("not implemented")
}
func (e *execAPITestEngine) SweepOrphanExecSessions(_ string, _ map[string]struct{}) error {
	e.sweepCalls.Add(1)
	return nil
}

func setupExecAPITest(t *testing.T, eng *execAPITestEngine) (*EdgeletAPIHandler, string) {
	t.Helper()
	db := store.GetInstance()
	_ = db.Close()
	if err := db.Open(t.TempDir()); err != nil {
		t.Fatalf("failed to open store db: %v", err)
	}
	if err := store.GetInstance().UpsertLocalWorkload(&models.LocalDeployedMicroservice{
		LocalUUID:    "ms-1",
		ManifestYAML: "apiVersion: edgelet.iofog.org/v1\nkind: Microservice\nmetadata:\n  name: test\nspec:\n  image: busybox\n",
		DesiredState: "running",
	}); err != nil {
		t.Fatalf("upsert local workload: %v", err)
	}
	eng.container = &engine.Container{ID: "0123456789abcdef0123456789abcdef"}
	processmanager.ConfigureEngineForTest(eng)
	processmanager.ResetExecRegistryForTest()
	t.Cleanup(func() {
		processmanager.ResetExecStartGateTimeoutForTest()
		processmanager.ResetExecRegistryForTest()
		processmanager.ResetProcessManagerEngineForTest()
	})
	return NewEdgeletAPIHandler(), "ms-1"
}

func decodeExecSuccessData(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var envelope apiSuccessEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode envelope: %v body=%s", err, rec.Body.String())
	}
	if !envelope.Success {
		t.Fatalf("expected success envelope: %s", rec.Body.String())
	}
	data, ok := envelope.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map data, got %T", envelope.Data)
	}
	return data
}

func decodeErrorEnvelope(t *testing.T, rec *httptest.ResponseRecorder) apiErrorEnvelope {
	t.Helper()
	var envelope apiErrorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode error envelope: %v body=%s", err, rec.Body.String())
	}
	return envelope
}

func interactiveExecCreateBody() string {
	b, err := json.Marshal(map[string]any{"command": containerexec.ShellCommandInteractive()})
	if err != nil {
		panic(err)
	}
	return string(b)
}

func TestHandleCreateExecSession_TwoConcurrentPOSTDistinctActive(t *testing.T) {
	eng := &execAPITestEngine{}
	handler, msSelector := setupExecAPITest(t, eng)

	create := func() map[string]any {
		req := httptest.NewRequest(http.MethodPost, "/v1/ms/"+msSelector+"/exec/sessions", bytes.NewBufferString(interactiveExecCreateBody()))
		rec := httptest.NewRecorder()
		handler.HandleMicroservices(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("create status=%d body=%s", rec.Code, rec.Body.String())
		}
		return decodeExecSuccessData(t, rec)
	}

	data1 := create()
	data2 := create()
	id1, ok := data1["sessionId"].(string)
	if !ok || id1 == "" {
		t.Fatalf("expected sessionId string in data1, got %v", data1["sessionId"])
	}
	id2, ok := data2["sessionId"].(string)
	if !ok || id2 == "" {
		t.Fatalf("expected sessionId string in data2, got %v", data2["sessionId"])
	}
	if id1 == id2 {
		t.Fatalf("expected distinct session ids, got %q and %q", id1, id2)
	}
	if data1["status"] != "ACTIVE" || data2["status"] != "ACTIVE" {
		t.Fatalf("expected ACTIVE status, got %v and %v", data1["status"], data2["status"])
	}
}

func TestHandleCreateExecSession_ExecStartTimeout(t *testing.T) {
	eng := &execAPITestEngine{neverReady: true}
	handler, msSelector := setupExecAPITest(t, eng)
	processmanager.SetExecStartGateTimeoutForTest(200 * time.Millisecond)

	req := httptest.NewRequest(http.MethodPost, "/v1/ms/"+msSelector+"/exec/sessions", bytes.NewBufferString(`{}`))
	rec := httptest.NewRecorder()
	handler.HandleMicroservices(rec, req)
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("expected 504, got %d body=%s", rec.Code, rec.Body.String())
	}
	envelope := decodeErrorEnvelope(t, rec)
	if envelope.Error.Code != ErrCodeExecStartTimeout {
		t.Fatalf("expected %s, got %s", ErrCodeExecStartTimeout, envelope.Error.Code)
	}
}

func TestHandleCreateExecSession_ShellThatEndsAtOnce(t *testing.T) {
	tests := []struct {
		name    string
		command error
		want    int
	}{
		{name: "completed", want: http.StatusOK},
		{name: "no shell", command: errors.New("no such file or directory"), want: http.StatusInternalServerError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			eng := &execAPITestEngine{command: func(io.Reader, io.Writer, io.Writer) error { return tt.command }}
			handler, msSelector := setupExecAPITest(t, eng)

			req := httptest.NewRequest(http.MethodPost, "/v1/ms/"+msSelector+"/exec/sessions", bytes.NewBufferString(`{}`))
			rec := httptest.NewRecorder()
			start := time.Now()
			handler.HandleMicroservices(rec, req)
			if elapsed := time.Since(start); elapsed > 5*time.Second {
				t.Fatalf("waited %v", elapsed)
			}
			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d, body=%s", rec.Code, tt.want, rec.Body.String())
			}
			if tt.command != nil && !strings.Contains(rec.Body.String(), tt.command.Error()) {
				t.Fatalf("the answer does not name the cause: %s", rec.Body.String())
			}
		})
	}
}

func TestHandleAttachExecSessionWS_ShellThatEndsAtOnceWithOutput(t *testing.T) {
	eng := &execAPITestEngine{exitCode: 3, command: func(_ io.Reader, stdout, _ io.Writer) error {
		_, err := io.WriteString(stdout, "no shell")
		return err
	}}
	handler, msSelector := setupExecAPITest(t, eng)

	req := httptest.NewRequest(http.MethodPost, "/v1/ms/"+msSelector+"/exec/sessions", bytes.NewBufferString(`{}`))
	rec := httptest.NewRecorder()
	start := time.Now()
	handler.HandleMicroservices(rec, req)
	if elapsed := time.Since(start); elapsed > 5*time.Second || rec.Code != http.StatusOK {
		t.Fatalf("status = %d after %v, body=%s", rec.Code, elapsed, rec.Body.String())
	}
	sessionID, ok := decodeExecSuccessData(t, rec)["sessionId"].(string)
	if !ok {
		t.Fatalf("no session id: %s", rec.Body.String())
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.handleAttachExecSessionWS(w, r, msSelector, sessionID)
	}))
	t.Cleanup(srv.Close)
	conn, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	_ = resp.Body.Close()
	t.Cleanup(func() { _ = conn.Close() })
	stdout, _, result := readExecForTest(t, conn)
	if stdout != "no shell" || result["exitCode"] != float64(3) {
		t.Fatalf("stdout = %q, result = %v", stdout, result)
	}
}

func TestHandleCreateExecSession_OneShotReturnsPending(t *testing.T) {
	eng := &execAPITestEngine{neverReady: true}
	handler, msSelector := setupExecAPITest(t, eng)
	processmanager.SetExecStartGateTimeoutForTest(200 * time.Millisecond)

	req := httptest.NewRequest(http.MethodPost, "/v1/ms/"+msSelector+"/exec/sessions", bytes.NewBufferString(`{"command":["nslookup","edgelet.local-dns-b"]}`))
	rec := httptest.NewRecorder()
	handler.HandleMicroservices(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for one-shot, got %d body=%s", rec.Code, rec.Body.String())
	}
	data := decodeExecSuccessData(t, rec)
	if data["status"] != "PENDING" {
		t.Fatalf("expected PENDING for one-shot, got %v", data["status"])
	}
}

func TestHandleAttachExecSessionWS_UnknownSessionReturns404(t *testing.T) {
	eng := &execAPITestEngine{}
	handler, msSelector := setupExecAPITest(t, eng)

	req := httptest.NewRequest(http.MethodGet, "/v1/ms/"+msSelector+"/exec/sessions/missing-id:attach", nil)
	rec := httptest.NewRecorder()
	handler.HandleMicroservices(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestHandleAttachExecSessionWS_LocalDetachDoesNotStopControllerSession(t *testing.T) {
	eng := &execAPITestEngine{}
	handler, msSelector := setupExecAPITest(t, eng)
	pm := processmanager.GetInstance()
	containerID := eng.container.ID
	controllerRuntimeID := containerID[:12] + "-exec-ctrl-ses"
	_ = processmanager.RegisterExecSessionForTest(&processmanager.ExecSessionRecord{
		SessionID:     "ctrl-session",
		MSUUID:        "ms-1",
		ContainerID:   containerID,
		RuntimeExecID: controllerRuntimeID,
		Owner:         processmanager.ExecOwnerController,
		Started:       true,
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/ms/"+msSelector+"/exec/sessions", bytes.NewBufferString(`{"command":["sh"]}`))
	rec := httptest.NewRecorder()
	handler.HandleMicroservices(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("create local session: status=%d body=%s", rec.Code, rec.Body.String())
	}
	data := decodeExecSuccessData(t, rec)
	localSessionID, ok := data["sessionId"].(string)
	if !ok || localSessionID == "" {
		t.Fatalf("expected sessionId in create response, got %v", data["sessionId"])
	}
	localRec, ok := pm.GetSession(localSessionID)
	if !ok {
		t.Fatal("expected local session in registry")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.handleAttachExecSessionWS(w, r, msSelector, localSessionID)
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial attach ws: %v", err)
	}
	_ = conn.Close()
	time.Sleep(100 * time.Millisecond)

	eng.stopMu.Lock()
	stops := append([]string(nil), eng.stopCalls...)
	eng.stopMu.Unlock()

	for _, stopped := range stops {
		if stopped == controllerRuntimeID {
			t.Fatalf("local detach stopped controller runtime exec %q", stopped)
		}
	}
	if _, ok := pm.GetSession("ctrl-session"); !ok {
		t.Fatal("controller session should remain in registry after local detach")
	}
	if _, ok := pm.GetSession(localSessionID); ok {
		t.Fatal("local session should be removed from registry after detach")
	}
	if localRec.RuntimeExecID != "" {
		foundLocalStop := false
		for _, stopped := range stops {
			if stopped == localRec.RuntimeExecID {
				foundLocalStop = true
				break
			}
		}
		if !foundLocalStop {
			t.Fatalf("expected local runtime exec %q to be stopped, stops=%v", localRec.RuntimeExecID, stops)
		}
	}
}

func TestHandleAttachExecSessionWS_ControllerSessionNotAttachable(t *testing.T) {
	eng := &execAPITestEngine{}
	handler, msSelector := setupExecAPITest(t, eng)
	_ = processmanager.RegisterExecSessionForTest(&processmanager.ExecSessionRecord{
		SessionID:     "ctrl-only",
		MSUUID:        "ms-1",
		ContainerID:   eng.container.ID,
		RuntimeExecID: "0123456789ab-exec-ctrl-on",
		Owner:         processmanager.ExecOwnerController,
		Started:       true,
	})

	req := httptest.NewRequest(http.MethodGet, "/v1/ms/"+msSelector+"/exec/sessions/ctrl-only:attach", nil)
	rec := httptest.NewRecorder()
	handler.HandleMicroservices(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for controller-owned session attach, got %d body=%s", rec.Code, rec.Body.String())
	}
}

// attachExecForTest creates a session without a terminal and attaches to it.
func attachExecForTest(t *testing.T, handler *EdgeletAPIHandler, msSelector string) *websocket.Conn {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/ms/"+msSelector+"/exec/sessions", bytes.NewBufferString(`{"command":["cmd"],"tty":false}`))
	rec := httptest.NewRecorder()
	handler.HandleMicroservices(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("create: status=%d body=%s", rec.Code, rec.Body.String())
	}
	sessionID, ok := decodeExecSuccessData(t, rec)["sessionId"].(string)
	if !ok {
		t.Fatal("no session id")
	}
	handlerDone := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		handler.handleAttachExecSessionWS(w, r, msSelector, sessionID)
	}))
	t.Cleanup(srv.Close)
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() {
		_ = conn.Close()
		<-handlerDone
	})
	return conn
}

// readExecForTest reads the session to its end.
func readExecForTest(t *testing.T, conn *websocket.Conn) (stdout, stderr string, result map[string]any) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	for {
		var event map[string]any
		if err := conn.ReadJSON(&event); err != nil {
			t.Fatalf("session ended without a result: %v (stdout %d bytes)", err, len(stdout))
		}
		line := fmt.Sprint(event["line"])
		switch event["stream"] {
		case "stdout":
			stdout += line
		case "stderr":
			stderr += line
		case "control":
			return stdout, stderr, event
		}
	}
}

func TestHandleAttachExecSessionWS_AllOutputBeforeExitCode(t *testing.T) {
	last := strings.Repeat("0123456789abcdef", 1024)
	eng := &execAPITestEngine{exitCode: 7, command: func(_ io.Reader, stdout, stderr io.Writer) error {
		_, _ = io.WriteString(stderr, "warning")
		_, _ = io.WriteString(stdout, last)
		return nil
	}}
	handler, msSelector := setupExecAPITest(t, eng)
	for i := range 100 {
		conn := attachExecForTest(t, handler, msSelector)
		stdout, stderr, result := readExecForTest(t, conn)
		_ = conn.Close()
		if stdout != last || stderr != "warning" {
			t.Fatalf("run %d: got %d of %d bytes, stderr %q", i, len(stdout), len(last), stderr)
		}
		if result["exitCode"] != float64(7) || result["error"] != nil {
			t.Fatalf("run %d: result %v", i, result)
		}
	}
	if eng.lastTTY.Load() {
		t.Fatal("the session has a terminal although the request asked for none")
	}
}

func TestHandleAttachExecSessionWS_CloseStdin(t *testing.T) {
	eng := &execAPITestEngine{command: func(stdin io.Reader, stdout, _ io.Writer) error {
		input, err := io.ReadAll(stdin)
		if err != nil {
			return err
		}
		_, _ = stdout.Write(input)
		return nil
	}}
	handler, msSelector := setupExecAPITest(t, eng)
	conn := attachExecForTest(t, handler, msSelector)
	// As input this text is data, only a text message is a control message.
	input := `{"type":"closeStdin"}`
	if err := conn.WriteMessage(websocket.BinaryMessage, []byte(input)); err != nil {
		t.Fatal(err)
	}
	if err := conn.WriteJSON(map[string]any{"type": "closeStdin"}); err != nil {
		t.Fatal(err)
	}
	stdout, _, result := readExecForTest(t, conn)
	if stdout != input || result["exitCode"] != float64(0) {
		t.Fatalf("stdout=%q result=%v", stdout, result)
	}
}

func TestHandleAttachExecSessionWS_FailedCommandIsNotSuccess(t *testing.T) {
	for _, beforeAttach := range []bool{true, false} {
		attached := make(chan struct{})
		eng := &execAPITestEngine{command: func(io.Reader, io.Writer, io.Writer) error {
			if !beforeAttach {
				<-attached
			}
			return errors.New("executable file not found")
		}}
		handler, msSelector := setupExecAPITest(t, eng)
		conn := attachExecForTest(t, handler, msSelector)
		close(attached)
		_, _, result := readExecForTest(t, conn)
		if result["exitCode"] != float64(1) || result["error"] != "executable file not found" {
			t.Fatalf("beforeAttach=%v: result %v", beforeAttach, result)
		}
	}
}

func TestHandleAttachExecSessionWS_KeepsMultibyteCharacters(t *testing.T) {
	want := "x" + strings.Repeat("ş€😀", 2000)
	eng := &execAPITestEngine{command: func(_ io.Reader, stdout, _ io.Writer) error {
		_, err := io.WriteString(stdout, want)
		return err
	}}
	handler, msSelector := setupExecAPITest(t, eng)
	stdout, _, _ := readExecForTest(t, attachExecForTest(t, handler, msSelector))
	if stdout != want {
		t.Fatalf("output changed: got %d bytes, want %d", len(stdout), len(want))
	}
}

func TestIncompleteUTF8Suffix(t *testing.T) {
	for in, want := range map[string]int{"": 0, "a": 0, "ş": 0, "a\xc5": 1, "\xe2\x82": 2, "\xf0\x9f\x98": 3, "\x80\x80\x80\x80": 0, "\xff": 0} {
		if got := incompleteUTF8Suffix([]byte(in)); got != want {
			t.Errorf("%q: got %d, want %d", in, got, want)
		}
	}
}

func TestHandleStopExecSession_WithUnreadOutput(t *testing.T) {
	ended := make(chan struct{})
	eng := &execAPITestEngine{command: func(_ io.Reader, stdout, _ io.Writer) error {
		defer close(ended)
		_, err := io.WriteString(stdout, "nobody reads this")
		return err
	}}
	handler, msSelector := setupExecAPITest(t, eng)
	req := httptest.NewRequest(http.MethodPost, "/v1/ms/"+msSelector+"/exec/sessions", bytes.NewBufferString(`{"command":["cmd"]}`))
	rec := httptest.NewRecorder()
	handler.HandleMicroservices(rec, req)
	id := fmt.Sprint(decodeExecSuccessData(t, rec)["sessionId"])
	rec = httptest.NewRecorder()
	handler.HandleMicroservices(rec, httptest.NewRequest(http.MethodDelete, "/v1/ms/"+msSelector+"/exec/sessions/"+id, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("delete: status=%d body=%s", rec.Code, rec.Body.String())
	}
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the output is still blocked after the stop")
	}
}

func TestHandleAttachExecSessionWS_LimitIsNotSuccess(t *testing.T) {
	old := localExecMaxDuration
	localExecMaxDuration = 50 * time.Millisecond
	t.Cleanup(func() { localExecMaxDuration = old })
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	eng := &execAPITestEngine{command: func(io.Reader, io.Writer, io.Writer) error {
		<-release
		return nil
	}}
	handler, msSelector := setupExecAPITest(t, eng)
	conn := attachExecForTest(t, handler, msSelector)
	_, _, result := readExecForTest(t, conn)
	message := fmt.Sprint(result["error"])
	if result["exitCode"] != float64(1) || !strings.Contains(message, "limit") {
		t.Fatalf("result %v", result)
	}
}

func TestHandleAttachExecSessionWS_EndsWhenOutputCannotBeDelivered(t *testing.T) {
	ended := make(chan struct{})
	eng := &execAPITestEngine{command: func(_ io.Reader, stdout, _ io.Writer) error {
		defer close(ended)
		for {
			if _, err := io.WriteString(stdout, "more output\n"); err != nil {
				return err
			}
		}
	}}
	handler, msSelector := setupExecAPITest(t, eng)
	conn := attachExecForTest(t, handler, msSelector)
	_ = conn.Close()
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the command still runs after its client left")
	}
}
