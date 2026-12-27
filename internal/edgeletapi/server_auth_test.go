package edgeletapi

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/auth"
	"github.com/eclipse-iofog/edgelet/internal/config"
	"github.com/eclipse-iofog/edgelet/internal/utils"
	"github.com/golang-jwt/jwt/v5"
)

// The token file of a node that has not joined a Controller works on both listeners.
// A token that Edgelet did not sign works on neither.
func TestServerBeforeProvisioningAcceptsOnlyItsOwnToken(t *testing.T) {
	origSnapCommon := utils.SNAPCommon
	utils.SNAPCommon = t.TempDir()
	cfg := config.GetInstance()
	origUUID, origKey := cfg.IOFogUUID, cfg.PrivateKey
	cfg.IOFogUUID, cfg.PrivateKey = "", ""
	t.Cleanup(func() {
		utils.SNAPCommon = origSnapCommon
		cfg.IOFogUUID, cfg.PrivateKey = origUUID, origKey
	})

	if err := auth.EnsureEdgeletAPITokenForCurrentState(); err != nil {
		t.Fatal(err)
	}
	ownBytes, err := os.ReadFile(filepath.Join(utils.GetConfigDir(), "edgelet-api"))
	if err != nil {
		t.Fatal(err)
	}
	own := string(ownBytes)
	claims := jwt.MapClaims{}
	if _, _, err := jwt.NewParser().ParseUnverified(own, claims); err != nil {
		t.Fatal(err)
	}
	unsigned, err := jwt.NewWithClaims(jwt.SigningMethodNone, claims).SignedString(jwt.UnsafeAllowNoneSignatureType)
	if err != nil {
		t.Fatal(err)
	}

	s := NewServer(0)
	s.unixSocketPath = filepath.Join(t.TempDir(), "api.sock")
	served := make(chan error, 1)
	go func() { served <- s.Start() }()
	select {
	case <-s.Ready():
	case err := <-served:
		t.Fatalf("server did not start: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("server did not start in time")
	}
	t.Cleanup(func() {
		if err := s.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})

	_, port, err := net.SplitHostPort(s.tcpListener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	listeners := map[string]struct {
		url       string
		transport *http.Transport
	}{
		"tcp": {
			url:       "https://127.0.0.1:" + port,
			transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}, // #nosec G402 -- test server
		},
		"unix": {
			url: "http://unix",
			transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", s.unixSocketPath)
			}},
		},
	}
	for name, l := range listeners {
		client := &http.Client{Transport: l.transport, Timeout: 10 * time.Second}
		t.Cleanup(l.transport.CloseIdleConnections)
		for _, tc := range []struct {
			token string
			want  int
		}{{own, http.StatusOK}, {unsigned, http.StatusUnauthorized}} {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, l.url+"/v1/auth/whoami", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(tc.token))
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Errorf("%s: status = %d, want %d: %s", name, resp.StatusCode, tc.want, body)
			}
		}
	}
}
