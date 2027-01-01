package gps

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/config"
)

func TestWebHandlerLookup_ParsesStringLatLon(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"latitude":"41.01384","longitude":"28.94966","ip_address":"203.0.113.10"}`))
	}))
	defer func() {
		server.Close()
	}()

	prevURL := ipAPIURL
	ipAPIURL = server.URL
	t.Cleanup(func() { ipAPIURL = prevURL })

	cfg := config.GetInstance()
	cfg.IPAddressExternal = "198.51.100.20"

	handler := NewWebHandler()
	got, err := handler.Lookup(t.Context())
	if err != nil {
		t.Fatalf("Lookup returned error: %v", err)
	}
	if got != "41.01384,28.94966" {
		t.Fatalf("unexpected coordinates: %s", got)
	}
	if cfg.GetIPAddressExternal() != "198.51.100.20" {
		t.Fatalf("location lookup changed external IP: %s", cfg.GetIPAddressExternal())
	}
}

func TestWebHandlerLookup_MissingLatLonFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ip_address":"203.0.113.10"}`))
	}))
	defer func() {
		server.Close()
	}()

	prevURL := ipAPIURL
	ipAPIURL = server.URL
	t.Cleanup(func() { ipAPIURL = prevURL })

	handler := NewWebHandler()
	if _, err := handler.Lookup(t.Context()); err == nil {
		t.Fatal("expected Lookup to fail when latitude/longitude are missing")
	}
}

func TestWebHandlerLookup_HTMLChallengeFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!DOCTYPE html><html><body>Just a moment...</body></html>`))
	}))
	defer func() {
		server.Close()
	}()

	prevURL := ipAPIURL
	ipAPIURL = server.URL
	t.Cleanup(func() { ipAPIURL = prevURL })

	handler := NewWebHandler()
	if _, err := handler.Lookup(t.Context()); err == nil {
		t.Fatal("expected Lookup to fail on an HTML challenge")
	}
}

func TestWebHandlerLookup_OutOfRangeFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"latitude":"91","longitude":"28.94966"}`))
	}))
	defer func() {
		server.Close()
	}()

	prevURL := ipAPIURL
	ipAPIURL = server.URL
	t.Cleanup(func() { ipAPIURL = prevURL })

	handler := NewWebHandler()
	if _, err := handler.Lookup(t.Context()); err == nil {
		t.Fatal("expected Lookup to fail when latitude is out of range")
	}
}
