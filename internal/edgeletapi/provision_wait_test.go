package edgeletapi

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/edgeletapi/handlers"
	"github.com/eclipse-iofog/edgelet/internal/fieldagent"
)

// The server's write timeout must not cut the answer of a provision that waited longer.
func TestProvisionAnswersConflictAfterWriteTimeout(t *testing.T) {
	const writeTimeout = 100 * time.Millisecond
	release := fieldagent.HoldProvisioningForTest(4 * writeTimeout)
	defer release()

	h := handlers.NewEdgeletAPIHandler()
	srv := httptest.NewUnstartedServer(accessLoggingMiddleware(h.HandleSystemProvision))
	srv.Config.ReadTimeout = writeTimeout
	srv.Config.WriteTimeout = writeTimeout
	srv.Start()
	defer srv.Close()

	resp, err := http.Post(srv.URL, "application/json", strings.NewReader(`{"provisioningKey":"key"}`))
	if err != nil {
		t.Fatalf("no answer: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(string(body), "cleanup of the previous deprovision is still running") {
		t.Fatalf("status %d, body %s", resp.StatusCode, body)
	}
}
