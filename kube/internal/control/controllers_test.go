package control

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"k8s.io/kubernetes/pkg/volume"
)

func TestControllersListed(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want bool
	}{
		"empty":         {"", false},
		"no controller": {"[+]ping ok\n[+]log ok\nhealthz check passed\n", false},
		"waiting lease": {"[+]leaderElection ok\nhealthz check passed\n", false},
		"created":       {"[+]leaderElection ok\n[+]persistentvolume-binder-controller ok\n", true},
		"failing check": {"[-]node-lifecycle-controller failed: reason withheld\n", true},
	} {
		if got := controllersListed([]byte(tc.body)); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func TestKubeletIsNotHeldBackForever(t *testing.T) {
	orig := controllersWait
	controllersWait = 200 * time.Millisecond
	t.Cleanup(func() { controllersWait = orig })
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	kubeconfig := filepath.Join(t.TempDir(), "admin.yaml")
	body := "apiVersion: v1\nkind: Config\nclusters:\n- name: a\n  cluster:\n    server: https://127.0.0.1:1\ncontexts:\n- name: a\n  context:\n    cluster: a\n    user: a\ncurrent-context: a\nusers:\n- name: a\n"
	if err := os.WriteFile(kubeconfig, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	waitControllers(t.Context(), kubeconfig, port)
	if waited := time.Since(start); waited < controllersWait || waited > 10*time.Second {
		t.Fatalf("waited %s", waited)
	}
	controllersWait = time.Minute
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := controllersCreated(ctx, kubeconfig, port); !errors.Is(err, context.Canceled) {
		t.Fatalf("error %v", err)
	}
}

// kubelet calls Init on the prober before Init on the first volume plugin.
func TestVolumePluginsWaitForControllers(t *testing.T) {
	var order []string
	manager := volume.VolumePluginMgr{}
	prober := heldProber{DynamicPluginProber: noPlugins{}, wait: func() { order = append(order, "wait") }}
	plugin := orderedPlugin{init: func() { order = append(order, "plugin") }}
	if err := manager.InitPlugins([]volume.VolumePlugin{plugin}, prober, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(order, []string{"wait", "plugin"}) {
		t.Fatalf("order %v", order)
	}
}

type noPlugins struct{}

func (noPlugins) Init() error { return nil }

func (noPlugins) Probe() ([]volume.ProbeEvent, error) { return nil, nil }

type orderedPlugin struct {
	volume.VolumePlugin
	init func()
}

func (p orderedPlugin) GetPluginName() string { return "example.com/ordered" }

func (p orderedPlugin) Init(volume.VolumeHost) error {
	p.init()
	return nil
}

func controllerHealth(ctx context.Context, t *testing.T, caFile string, port int) []byte {
	t.Helper()
	ca, err := os.ReadFile(caFile)
	if err != nil {
		t.Error(err)
		return nil
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+net.JoinHostPort("127.0.0.1", strconv.Itoa(port))+"/healthz?verbose", nil)
	if err != nil {
		t.Error(err)
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Error(err)
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Error(err)
	}
	return body
}
