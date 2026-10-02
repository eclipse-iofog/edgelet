package admission

import (
	"crypto"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
)

// A node that cannot reach the registry admits a transferred image on bundles
// delivered beside it, verified like fetched ones.
func TestAdmission_LocalBundlesWhenTheRegistryIsUnreachable(t *testing.T) {
	reg := newFakeRegistry(t, true)
	k, stranger := mustKey(t), mustKey(t)
	d := reg.pushImage("lab/app", "1.0", "transferred")
	hex := strings.TrimPrefix(d, "sha256:")
	reg.mu.Lock()
	reg.down = true
	reg.mu.Unlock()
	dir := t.TempDir()
	node := func() engine.ContainerEngine {
		w, err := Wrap(&fakeEngine{images: []engine.ImageInfo{{RepoTags: []string{reg.host() + "/lab/app:1.0"}, Digest: d}}}, &Config{
			Keys: []crypto.PublicKey{&k.PublicKey}, BundleDirs: []string{dir},
			InsecureRegistries: []string{reg.host()}, HTTPClient: reg.srv.Client(),
		})
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	run := func() error {
		_, err := node().CreateContainer(&models.Microservice{ImageName: reg.host() + "/lab/app:1.0"}, "h")
		return err
	}
	if err := run(); err == nil {
		t.Fatal("no registry and no local bundle: must be refused")
	}
	// A bundle by a key the node does not trust is not enough.
	if err := os.WriteFile(filepath.Join(dir, hex+".json"), signFor(t, stranger, d), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run(); err == nil || !strings.Contains(err.Error(), "no local bundle is acceptable") {
		t.Fatalf("a stranger's bundle must be refused, got %v", err)
	}
	// The publisher's own bundle, delivered as a JSON array beside the stranger's.
	if err := os.WriteFile(filepath.Join(dir, "lab-app-"+hex+".bundles.json"),
		[]byte("["+string(signFor(t, k, d))+"]"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run(); err != nil {
		t.Fatalf("the publisher's local bundle must admit it: %v", err)
	}
}
