package control

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/eclipse-iofog/edgelet-kube/internal/config"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"
)

// assertNodeProxy checks that the API reaches kubelet on a node whose
// hostname resolves to loopback.
func assertNodeProxy(ctx context.Context, t *testing.T, client kubernetes.Interface, srv config.Server) {
	t.Helper()
	ips, err := hostInterfaceIPs()
	if err != nil {
		t.Fatal(err)
	}
	address := ""
	for _, ip := range ips {
		if ip.To4() != nil && validNodeIP(ip) {
			address = ip.String()
			break
		}
	}
	if address == "" {
		t.Log("no IPv4 address on this host, so the node proxy is not checked")
		return
	}

	// The kubelet certificate for this address, from the CA the API trusts.
	srv.NodeIP = address
	if _, err := ensureCerts(srv); err != nil {
		t.Fatal(err)
	}
	dir := tlsDir(srv.DataDir)
	pair, err := tls.LoadX509KeyPair(filepath.Join(dir, "kubelet-serving.crt"), filepath.Join(dir, "kubelet-serving.key"))
	if err != nil {
		t.Fatal(err)
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", net.JoinHostPort(address, "0"))
	if err != nil {
		t.Fatal(err)
	}
	kubelet := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "kubelet answered")
	}))
	_ = kubelet.Listener.Close()
	kubelet.Listener = listener
	kubelet.TLS = &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12}
	kubelet.StartTLS()
	t.Cleanup(kubelet.Close)

	const name = "loopback-name"
	if _, err := client.CoreV1().Nodes().Create(ctx, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	// The controllers update a new node too, so a conflict is tried again.
	if err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		node, err := client.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		node.Status.Addresses = []corev1.NodeAddress{
			{Type: corev1.NodeHostName, Address: "localhost"},
			{Type: corev1.NodeInternalIP, Address: address},
		}
		node.Status.DaemonEndpoints.KubeletEndpoint.Port = int32(listener.Addr().(*net.TCPAddr).Port) // #nosec G115 -- a TCP port fits
		_, err = client.CoreV1().Nodes().UpdateStatus(ctx, node, metav1.UpdateOptions{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	body, err := client.CoreV1().RESTClient().Get().Resource("nodes").Name(name).SubResource("proxy").Suffix("configz").DoRaw(ctx)
	if err != nil {
		t.Fatalf("node proxy: %v\n%s", err, body)
	}
	if string(body) != "kubelet answered" {
		t.Fatalf("node proxy answered %q", body)
	}
}
