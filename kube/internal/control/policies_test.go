package control

import (
	"context"
	"testing"

	"github.com/eclipse-iofog/edgelet-kube/internal/config"
	"github.com/eclipse-iofog/edgelet-kube/internal/netpol"
)

func TestNetworkPolicy(t *testing.T) {
	origStart, origRemove := startPolicies, removePolicies
	t.Cleanup(func() { startPolicies, removePolicies = origStart, origRemove })
	var started []netpol.Config
	removed := 0
	startPolicies = func(_ context.Context, cfg netpol.Config) { started = append(started, cfg) }
	removePolicies = func(context.Context) error {
		removed++
		return nil
	}

	srv := config.Defaults()
	if err := networkPolicy(srv, "admin.yaml", "n1")(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(started) != 1 || removed != 0 {
		t.Fatalf("on by default: %d starts, %d removals", len(started), removed)
	}
	if cfg := started[0]; cfg.Kubeconfig != "admin.yaml" || cfg.Node != "n1" || cfg.ServiceCIDR != srv.ServiceCIDR || cfg.NodePorts != srv.ServiceNodePortRange {
		t.Fatalf("configuration %+v", cfg)
	}
	srv.DisableNetworkPolicy = true
	if err := networkPolicy(srv, "admin.yaml", "n1")(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(started) != 1 || removed != 1 {
		t.Fatalf("disabled: %d starts, %d removals", len(started), removed)
	}
}
