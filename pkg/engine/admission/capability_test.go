package admission

import (
	"crypto"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
)

// The host network and privilege are reserved for keys whose scope grants them:
// an image signed by a key scoped to its repository runs, but
// not in the node's network namespace or privileged, unless that key holds the
// capability.
func TestAdmission_HostNetworkNeedsTheCapability(t *testing.T) {
	reg := newFakeRegistry(t, true)
	tenant, adapter := mustKey(t), mustKey(t)
	app := reg.pushImage("lab/app", "1.0", "tenant content")
	reg.attach("lab/app", app, signFor(t, tenant, app), app)
	ot := reg.pushImage("lab/ot-adapters", "1.0", "adapter content")
	reg.attach("lab/ot-adapters", ot, signFor(t, tenant, ot), ot)
	reg.attach("lab/ot-adapters", ot, signFor(t, adapter, ot), ot)
	tfp, _ := keyFingerprint(&tenant.PublicKey)
	afp, _ := keyFingerprint(&adapter.PublicKey)
	w, err := Wrap(&fakeEngine{images: []engine.ImageInfo{
		{RepoTags: []string{reg.host() + "/lab/app:1.0"}, Digest: app},
		{RepoTags: []string{reg.host() + "/lab/ot-adapters:1.0"}, Digest: ot},
	}}, &Config{
		Keys:               []crypto.PublicKey{&tenant.PublicKey, &adapter.PublicKey},
		KeyScopes:          map[string][]string{tfp: {"lab/*"}, afp: {"lab/ot-adapters", "+host-network"}},
		InsecureRegistries: []string{reg.host()},
		HTTPClient:         reg.srv.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	appRef, otRef := reg.host()+"/lab/app:1.0", reg.host()+"/lab/ot-adapters:1.0"

	if _, err := w.CreateContainer(&models.Microservice{ImageName: appRef}, "h"); err != nil {
		t.Fatalf("a tenant image on the bridge must run: %v", err)
	}
	_, err = w.CreateContainer(&models.Microservice{ImageName: appRef, HostNetworkMode: true}, "h")
	if !errors.Is(err, ErrNoTrustedKey) || !strings.Contains(err.Error(), "host-network") {
		t.Fatalf("a tenant image must not get the host network, got %v", err)
	}
	if _, err := w.CreateContainer(&models.Microservice{ImageName: otRef, HostNetworkMode: true}, "h"); err != nil {
		t.Fatalf("the adapter key grants the host network: %v", err)
	}
	_, err = w.CreateContainer(&models.Microservice{ImageName: otRef, HostNetworkMode: true, IsPrivileged: true}, "h")
	if !errors.Is(err, ErrNoTrustedKey) || !strings.Contains(err.Error(), "privileged") {
		t.Fatalf("host-network does not grant privileged, got %v", err)
	}
	// An admission cached without capabilities does not carry over to a request
	// for them: the cached bundle is by the tenant key, which grants none.
	if _, err := w.CreateContainer(&models.Microservice{ImageName: appRef}, "h"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.CreateContainer(&models.Microservice{ImageName: appRef, IsPrivileged: true}, "h"); !errors.Is(err, ErrNoTrustedKey) {
		t.Fatalf("a cached admission must not grant privilege, got %v", err)
	}
}

// An unscoped key -- trusted for every repository -- holds no capabilities.
func TestAdmission_UnscopedKeyHoldsNoCapabilities(t *testing.T) {
	reg := newFakeRegistry(t, true)
	k := mustKey(t)
	d := reg.pushImage("lab/app", "1.0", "content")
	reg.attach("lab/app", d, signFor(t, k, d), d)
	w, err := Wrap(&fakeEngine{images: []engine.ImageInfo{{RepoTags: []string{reg.host() + "/lab/app:1.0"}, Digest: d}}}, &Config{
		Keys:               []crypto.PublicKey{&k.PublicKey},
		InsecureRegistries: []string{reg.host()},
		HTTPClient:         reg.srv.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.CreateContainer(&models.Microservice{ImageName: reg.host() + "/lab/app:1.0", HostNetworkMode: true}, "h"); !errors.Is(err, ErrNoTrustedKey) {
		t.Fatalf("capabilities must be granted explicitly, got %v", err)
	}
}

func TestLoadKeys_CapabilityLines(t *testing.T) {
	dir := t.TempDir()
	k := mustKey(t)
	if err := os.WriteFile(filepath.Join(dir, "ot.pub"), pubPEM(t, k.Public()), 0o644); err != nil {
		t.Fatal(err)
	}
	scope := filepath.Join(dir, "ot.scope")
	if err := os.WriteFile(scope, []byte("lab/ot-adapters\n+host-network\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, scopes, _, err := LoadKeys([]string{dir})
	if err != nil {
		t.Fatal(err)
	}
	fp, _ := keyFingerprint(k.Public())
	if got := scopes[fp]; len(got) != 2 || !scopeGrants(got, []string{CapHostNetwork}) || scopeAllows(got, "+host-network") {
		t.Fatalf("scope entries: %v", got)
	}
	// A misspelt capability is an error, not a silent no-grant.
	if err := os.WriteFile(scope, []byte("lab/ot-adapters\n+host-networking\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := LoadKeys([]string{dir}); err == nil {
		t.Fatal("an unknown capability must be refused")
	}
}
