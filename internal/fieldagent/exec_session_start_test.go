package fieldagent

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/config"
	"github.com/eclipse-iofog/edgelet/internal/processmanager"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/vmihailenco/msgpack/v5"
)

// shortExecEngine runs sessions that end at once, before anyone sees them running.
type shortExecEngine struct {
	controllerRegisterTestEngine
	output  string
	err     error
	stopped atomic.Bool
}

func (e *shortExecEngine) GetContainer(string) (*engine.Container, error) {
	return &engine.Container{ID: "0123456789abcdef0123456789abcdef"}, nil
}

func (e *shortExecEngine) CreateExecSession(_, execID string, _ []string, _ bool) (string, error) {
	return execID, nil
}

func (e *shortExecEngine) StartExecSession(_ string, _ io.Reader, stdout, _ io.Writer) error {
	if e.output != "" {
		if _, err := io.WriteString(stdout, e.output); err != nil {
			return err
		}
	}
	return e.err
}

func (e *shortExecEngine) GetExecSessionStatus(string) (bool, error) { return false, nil }
func (e *shortExecEngine) StopExecSession(string) error {
	e.stopped.Store(true)
	return nil
}

type execTestFrame struct {
	Type uint8  `msgpack:"type"`
	Data []byte `msgpack:"data"`
}

func waitForExecTest(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if done() {
			return
		}
	}
	t.Fatalf("no %s", what)
}

func TestExecSessionManager_SessionThatEndsAtOnce(t *testing.T) {
	tests := []struct {
		name          string
		activateAfter time.Duration
		dropFirst     bool // the first connection ends before the activation
		eng           *shortExecEngine
	}{
		{name: "completed before the activation", activateAfter: 300 * time.Millisecond, eng: &shortExecEngine{output: "hello"}},
		{name: "completed during the activation", eng: &shortExecEngine{output: "hello"}},
		{name: "failed before the activation", activateAfter: 300 * time.Millisecond, eng: &shortExecEngine{err: errors.New("no such file or directory")}},
		{name: "failed during the activation", eng: &shortExecEngine{err: errors.New("no such file or directory")}},
		{name: "connection lost before the activation", dropFirst: true, eng: &shortExecEngine{err: errors.New("no such file or directory")}},
	}
	setupExecTestJWT(t)
	// A controller that does not answer the close message must not keep the session.
	answerTimeout := execCloseAnswerTimeout
	execCloseAnswerTimeout = 100 * time.Millisecond
	t.Cleanup(func() { execCloseAnswerTimeout = answerTimeout })
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			frames := make(chan execTestFrame, 16)
			var connections atomic.Int32
			upgrader := websocketUpgrader()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := upgrader.Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer conn.Close()
				if connections.Add(1) == 1 && tt.dropFirst {
					return
				}
				defer close(frames)
				time.Sleep(tt.activateAfter)
				activation, err := msgpack.Marshal(map[string]any{"type": ExecTypeActivation, "data": []byte("{}")})
				if err != nil || conn.WriteMessage(websocket.BinaryMessage, activation) != nil {
					return
				}
				for {
					_, data, err := conn.ReadMessage()
					if err != nil {
						return
					}
					var frame execTestFrame
					if msgpack.Unmarshal(data, &frame) == nil {
						frames <- frame
					}
				}
			}))
			t.Cleanup(srv.Close)

			cfg := config.GetInstance()
			previousURL := cfg.ControllerURL
			cfg.ControllerURL = srv.URL
			t.Cleanup(func() { cfg.ControllerURL = previousURL })
			processmanager.ConfigureEngineForTest(tt.eng)
			t.Cleanup(processmanager.ResetProcessManagerEngineForTest)
			esm := &ExecSessionManager{
				activeSessions:    make(map[string]*ExecSessionInfo),
				webSocketHandlers: make(map[string]*ExecSessionWebSocketHandler),
				processManager:    processmanager.GetInstance(),
			}

			sessionID := uuid.NewString()
			start := time.Now()
			polled := []*ExecSession{{SessionID: sessionID, MicroserviceUUID: "ms-short"}}
			esm.HandleExecSessions(polled)
			if elapsed := time.Since(start); elapsed > 5*time.Second {
				t.Fatalf("changes from the controller waited %v", elapsed)
			}
			t.Cleanup(func() { esm.HandleExecSessions(nil) })
			if tt.dropFirst {
				handler := GetExecSessionWebSocketHandler(sessionID, "ms-short")
				waitForExecTest(t, "the lost connection", func() bool { return !handler.IsConnected() })
				esm.HandleExecSessions(polled)
			}

			var output []byte
			timeout := time.After(5 * time.Second)
			for {
				select {
				case frame, ok := <-frames:
					if !ok {
						t.Fatal("connection closed without a close message")
					}
					if frame.Type == ExecTypeStdout {
						output = append(output, frame.Data...)
						continue
					}
					if frame.Type != ExecTypeClose {
						t.Fatalf("unexpected frame type %d", frame.Type)
					}
					if string(output) != tt.eng.output {
						t.Fatalf("output before the close message = %q, want %q", output, tt.eng.output)
					}
					waitForExecTest(t, "the end of the session", func() bool {
						// A failed session has left the engine already.
						return esm.GetCallback(sessionID) == nil && (tt.eng.err != nil || tt.eng.stopped.Load())
					})
					return
				case <-timeout:
					t.Fatal("no close message")
				}
			}
		})
	}
}
