package control

import (
	"net"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestNodeKeepsItsFirstName(t *testing.T) {
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	srv := testServer(t)
	srv.NodeName = ""
	if name, err := NodeName(srv); err != nil || name != host {
		t.Fatalf("new node: %q %v", name, err)
	}
	srv.NodeName = "first"
	if _, err := ensureCerts(srv); err != nil {
		t.Fatal(err)
	}
	srv.NodeName = ""
	if name, err := NodeName(srv); err != nil || name != "first" {
		t.Fatalf("after a change of the host name: %q %v", name, err)
	}
	srv.NodeName = "first"
	if name, err := NodeName(srv); err != nil || name != "first" {
		t.Fatalf("same name set: %q %v", name, err)
	}
	srv.NodeName = "second"
	if _, err := ensureCerts(srv); err == nil || !strings.Contains(err.Error(), `created as "first"`) {
		t.Fatalf("got %v", err)
	}
}

func TestServingCertFollowsAddress(t *testing.T) {
	srv := testServer(t)
	srv.NodeIP = "192.0.2.1"
	paths, err := ensureCerts(srv)
	if err != nil {
		t.Fatal(err)
	}
	first, key, err := loadPair(paths.ServingCert, paths.ServingKey)
	if err != nil {
		t.Fatal(err)
	}
	srv.NodeIP = "192.0.2.2"
	srv.TLSSan = append(srv.TLSSan, "cluster.example")
	if _, err := ensureCerts(srv); err != nil {
		t.Fatal(err)
	}
	second, same, err := loadPair(paths.ServingCert, paths.ServingKey)
	if err != nil {
		t.Fatal(err)
	}
	if !same.Equal(key) || second.Equal(first) {
		t.Fatal("want a new certificate for the same key")
	}
	if !slices.ContainsFunc(second.IPAddresses, net.ParseIP("192.0.2.2").Equal) || !slices.Contains(second.DNSNames, "cluster.example") {
		t.Fatalf("certificate has %v %v", second.IPAddresses, second.DNSNames)
	}
}
