package client

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// dialExecServer returns a client connection to a server that runs serve.
func dialExecServer(t *testing.T, serve func(*websocket.Conn)) *websocket.Conn {
	t.Helper()
	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		serve(conn)
	}))
	t.Cleanup(srv.Close)
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func TestStreamExecKeepsOutputAndExitCodeAfterStdinEnds(t *testing.T) {
	conn := dialExecServer(t, func(c *websocket.Conn) {
		var input []byte
		for {
			messageType, msg, err := c.ReadMessage()
			if err != nil {
				t.Errorf("client left before the end of the command: %v", err)
				return
			}
			if messageType == websocket.TextMessage {
				if !strings.Contains(string(msg), `"closeStdin"`) {
					t.Errorf("unexpected control message %s", msg)
				}
				break
			}
			input = append(input, msg...)
		}
		time.Sleep(50 * time.Millisecond)
		_ = c.WriteJSON(map[string]any{"stream": "stdout", "line": "got " + string(input)})
		_ = c.WriteJSON(map[string]any{"stream": "stderr", "line": "warning"})
		_ = c.WriteJSON(map[string]any{"stream": "control", "exitCode": 7})
	})
	var stdout, stderr bytes.Buffer
	code, err := streamExec(conn, false, strings.NewReader("input"), &stdout, &stderr)
	if err != nil || code != 7 {
		t.Fatalf("code=%d err=%v, want 7", code, err)
	}
	if stdout.String() != "got input" || stderr.String() != "warning" {
		t.Fatalf("stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
}

func TestStreamExecErrors(t *testing.T) {
	tests := []struct {
		name  string
		serve func(*websocket.Conn)
		want  string
	}{
		{"connection lost", func(c *websocket.Conn) {
			_ = c.WriteJSON(map[string]any{"stream": "stdout", "line": "partial"})
		}, "ended before the command did"},
		{"closed without a result", func(c *websocket.Conn) {
			_ = c.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
		}, "ended before the command did"},
		{"command did not start", func(c *websocket.Conn) {
			_ = c.WriteJSON(map[string]any{"stream": "control", "exitCode": 1, "error": "executable file not found"})
		}, "executable file not found"},
		{"no exit code", func(c *websocket.Conn) {
			_ = c.WriteJSON(map[string]any{"stream": "control"})
		}, "no exit code"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conn := dialExecServer(t, tt.serve)
			_, err := streamExec(conn, false, strings.NewReader(""), io.Discard, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err=%v, want %q", err, tt.want)
			}
		})
	}
}
