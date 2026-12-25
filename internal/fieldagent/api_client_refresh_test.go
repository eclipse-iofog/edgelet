package fieldagent

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/models"
)

// oldController refuses every request at once, so that a request to it does not retry.
func oldController(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "old controller", http.StatusBadRequest)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// useClientOfCurrentConfig gives the agent the client that a daemon has before a config change.
func useClientOfCurrentConfig(t *testing.T, fa *FieldAgent) {
	t.Helper()
	client, err := NewAPIClient()
	if err != nil {
		t.Fatalf("NewAPIClient: %v", err)
	}
	fa.setAPIClient(client)
}

func TestProvisionUsesControllerURLOfCurrentConfig(t *testing.T) {
	fa := newReprovisionTestAgent(t, newSlowStopEngine())
	newURL := fa.config.ControllerURL
	fa.config.ControllerURL = oldController(t).URL
	useClientOfCurrentConfig(t, fa)

	fa.config.ControllerURL = newURL
	if err := fa.Provision("key"); err != nil {
		t.Fatalf("provision: %v", err)
	}
	if n := provisionRequests.Load(); n != 1 {
		t.Errorf("provision requests at the new controller = %d, want 1", n)
	}
}

func TestProvisionUsesCertificateOfCurrentConfig(t *testing.T) {
	fa := newReprovisionTestAgent(t, newSlowStopEngine())
	plain := reprovisionTestController(t)
	srv := httptest.NewTLSServer(plain.Config.Handler)
	t.Cleanup(srv.Close)

	prevSecure, prevCert := fa.config.SecureMode, fa.config.ControllerCert
	t.Cleanup(func() { fa.config.SecureMode, fa.config.ControllerCert = prevSecure, prevCert })
	certPath := filepath.Join(t.TempDir(), "controller.crt")
	fa.config.ControllerURL = srv.URL
	fa.config.SecureMode = true
	fa.config.ControllerCert = certPath
	useClientOfCurrentConfig(t, fa)

	// The certificate command writes to the same path, so the path alone shows no change.
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		t.Fatalf("write certificate: %v", err)
	}
	if err := fa.Provision("key"); err != nil {
		t.Fatalf("provision: %v", err)
	}
	if n := provisionRequests.Load(); n != 1 {
		t.Errorf("provision requests = %d, want 1", n)
	}
}

func TestRefreshedClientUsesSecureModeOfCurrentConfig(t *testing.T) {
	fa := newReprovisionTestAgent(t, newSlowStopEngine())
	prev := fa.config.SecureMode
	t.Cleanup(func() { fa.config.SecureMode = prev })
	for _, secure := range []bool{false, true, false} {
		fa.config.SecureMode = secure
		client, err := fa.refreshAPIClient()
		if err != nil {
			t.Fatalf("refresh: %v", err)
		}
		transport, ok := client.httpClient.Transport.(*http.Transport)
		if !ok {
			t.Fatalf("transport = %T", client.httpClient.Transport)
		}
		if got := !transport.TLSClientConfig.InsecureSkipVerify; got != secure {
			t.Errorf("certificate check = %v with secure mode %v", got, secure)
		}
	}
}

func TestUpdateReplacesAPIClientBeforeItReturns(t *testing.T) {
	fa := newReprovisionTestAgent(t, newSlowStopEngine())
	fa.state.SetControllerStatus(models.ControllerStatusNotProvisioned) // no fog config is posted
	newURL := fa.config.ControllerURL
	fa.config.ControllerURL = oldController(t).URL
	useClientOfCurrentConfig(t, fa)

	fa.config.ControllerURL = newURL
	if err := fa.Update(); err != nil {
		t.Fatalf("update: %v", err)
	}
	if got := fa.getAPIClient().baseURL; got != newURL {
		t.Errorf("client address after the update = %q, want %q", got, newURL)
	}
	if got := fa.orchestrator.apiClient; got != fa.getAPIClient() {
		t.Error("the orchestrator still has the old client")
	}
}
