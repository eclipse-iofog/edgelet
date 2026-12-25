package fieldagent

import (
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/config"
)

func TestExecSessionRunning(t *testing.T) {
	tests := []struct {
		name   string
		status any
		want   bool
	}{
		{name: "nil", status: nil, want: false},
		{name: "false", status: false, want: false},
		{name: "true", status: true, want: true},
		{name: "wrong type", status: "running", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := execSessionRunning(tt.status); got != tt.want {
				t.Fatalf("execSessionRunning(%v) = %v, want %v", tt.status, got, tt.want)
			}
		})
	}
}

func TestSessionWebSocketURL_ControllerURLTrailingSlash(t *testing.T) {
	cfg := config.GetInstance()
	origURL := cfg.ControllerURL
	t.Cleanup(func() { cfg.ControllerURL = origURL })

	bases := []struct {
		name          string
		controllerURL string
		wantBase      string
	}{
		{"http", "http://controller.example.com:51121/api/v3", "ws://controller.example.com:51121/api/v3"},
		{"http trailing slash", "http://controller.example.com:51121/api/v3/", "ws://controller.example.com:51121/api/v3"},
		{"https", "https://controller.example.com/api/v3", "wss://controller.example.com/api/v3"},
		{"https trailing slash", "https://controller.example.com/api/v3/", "wss://controller.example.com/api/v3"},
	}
	sessions := []struct {
		name     string
		url      func(t *testing.T) string
		wantPath string
	}{
		{
			name: "exec",
			url: func(t *testing.T) string {
				h := newExecSessionWebSocketHandler("session-1", "ms-1")
				if h == nil {
					t.Fatal("handler is nil")
				}
				t.Cleanup(h.cancel)
				return h.controllerWsURL
			},
			wantPath: "/agent/exec/microservice/ms-1/session-1",
		},
		{
			name: "microservice logs",
			url: func(t *testing.T) string {
				h := newLogSessionWebSocketHandler("session-1", "ms-1", "", true)
				if h == nil {
					t.Fatal("handler is nil")
				}
				t.Cleanup(h.cancel)
				return h.controllerWsURL
			},
			wantPath: "/agent/logs/microservice/ms-1/session-1",
		},
		{
			name: "agent logs",
			url: func(t *testing.T) string {
				h := newLogSessionWebSocketHandler("session-1", "", "agent-1", false)
				if h == nil {
					t.Fatal("handler is nil")
				}
				t.Cleanup(h.cancel)
				return h.controllerWsURL
			},
			wantPath: "/agent/logs/iofog/agent-1/session-1",
		},
	}

	for _, session := range sessions {
		for _, base := range bases {
			t.Run(session.name+"/"+base.name, func(t *testing.T) {
				cfg.ControllerURL = base.controllerURL
				want := base.wantBase + session.wantPath
				if got := session.url(t); got != want {
					t.Errorf("controllerWsURL = %q, want %q", got, want)
				}
				if cfg.ControllerURL != base.controllerURL {
					t.Errorf("ControllerURL changed to %q, want %q", cfg.ControllerURL, base.controllerURL)
				}
			})
		}
	}
}
