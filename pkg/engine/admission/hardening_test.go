package admission

// Tests for the admission hardening: the verify-then-create
// race, a cache that takes nothing on trust, key scopes, and key sources that
// stay unreadable.

import (
	"crypto"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
)

// reportingEngine is a fakeEngine whose runtime reports which image it actually
// pinned when it created a container, as the embedded containerd engine does.
type reportingEngine struct {
	fakeEngine
	pinned  []string // what ContainerImageDigests answers
	removed []string
}

func (r *reportingEngine) ContainerImageDigests(string) ([]string, error) { return r.pinned, nil }
func (r *reportingEngine) RemoveContainer(id string, _ bool) error {
	r.removed = append(r.removed, id)
	return nil
}

// The race: the tag was verified as the signed image, but by the time the
// runtime created the container it resolved to another one. The container must
// be removed before anything starts it, and the admission refused.
func TestAdmission_ContainerCreatedFromAnotherImageIsRemovedAndDenied(t *testing.T) {
	reg := newFakeRegistry(t, true)
	key := mustKey(t)
	signed := reg.pushImage("lab/app", "1.0", "signed")
	reg.attach("lab/app", signed, signFor(t, key, signed), signed)
	unsigned := digestOf([]byte("unsigned"))
	ref := reg.host() + "/lab/app:1.0"

	inner := &reportingEngine{
		fakeEngine: fakeEngine{images: []engine.ImageInfo{{RepoTags: []string{ref}, Digest: signed}}},
		pinned:     []string{unsigned},
	}
	_, err := wrapFor(t, inner, reg, key, ScopeCatalog, "").CreateContainer(&models.Microservice{ImageName: ref, MicroserviceUUID: "ms"}, "h")
	if err == nil || !strings.Contains(err.Error(), "not from the verified") {
		t.Fatalf("a container created from an unverified image must be refused, got %v", err)
	}
	if len(inner.removed) != 1 || inner.removed[0] != "cid" {
		t.Fatalf("the container must be removed, removed=%v", inner.removed)
	}
}

func TestAdmission_ContainerCreatedFromTheVerifiedImageAdmitted(t *testing.T) {
	reg := newFakeRegistry(t, true)
	key := mustKey(t)
	signed := reg.pushImage("lab/app", "1.0", "signed")
	reg.attach("lab/app", signed, signFor(t, key, signed), signed)
	ref := reg.host() + "/lab/app:1.0"
	local := []engine.ImageInfo{{RepoTags: []string{ref}, Digest: signed}}

	// One candidate, or several local images sharing the config (another tag
	// of the same content): the verified digest among them is enough.
	for name, pinned := range map[string][]string{
		"one":     {signed},
		"several": {digestOf([]byte("same config, another manifest")), signed},
	} {
		inner := &reportingEngine{fakeEngine: fakeEngine{images: local}, pinned: pinned}
		if _, err := wrapFor(t, inner, reg, key, ScopeCatalog, "").CreateContainer(&models.Microservice{ImageName: ref}, "h"); err != nil {
			t.Fatalf("%s: the verified image must be admitted: %v", name, err)
		}
		if len(inner.removed) != 0 {
			t.Fatalf("%s: nothing must be removed, removed=%v", name, inner.removed)
		}
	}
}

// blockingEngine holds CreateContainer until released, and records when a pull
// of the same reference reaches it.
type blockingEngine struct {
	fakeEngine
	release  chan struct{}
	entered  chan struct{}
	mu       sync.Mutex
	pulledAt time.Time
	doneAt   time.Time
}

func (b *blockingEngine) CreateContainer(ms *models.Microservice, h string) (string, error) {
	close(b.entered)
	<-b.release
	b.mu.Lock()
	b.doneAt = time.Now()
	b.mu.Unlock()
	return b.fakeEngine.CreateContainer(ms, h)
}

func (b *blockingEngine) PullImage(string, *models.Registry, *engine.PullImageOptions) error {
	b.mu.Lock()
	b.pulledAt = time.Now()
	b.mu.Unlock()
	return nil
}

// This daemon's own pull of the same tag must not land between verification
// and creation: it waits for the admission in flight.
func TestAdmission_PullOfTheSameReferenceWaitsForAnAdmissionInFlight(t *testing.T) {
	reg := newFakeRegistry(t, true)
	key := mustKey(t)
	signed := reg.pushImage("lab/app", "1.0", "signed")
	reg.attach("lab/app", signed, signFor(t, key, signed), signed)
	ref := reg.host() + "/lab/app:1.0"
	inner := &blockingEngine{
		fakeEngine: fakeEngine{images: []engine.ImageInfo{{RepoTags: []string{ref}, Digest: signed}}},
		release:    make(chan struct{}),
		entered:    make(chan struct{}),
	}
	w := wrapFor(t, inner, reg, key, ScopeCatalog, "")

	created := make(chan error, 1)
	go func() {
		_, err := w.CreateContainer(&models.Microservice{ImageName: ref}, "h")
		created <- err
	}()
	<-inner.entered
	pulled := make(chan struct{})
	go func() {
		_ = w.PullImage(ref, nil, nil)
		close(pulled)
	}()
	select {
	case <-pulled:
		t.Fatal("a pull of the same reference must wait for the admission in flight")
	case <-time.After(200 * time.Millisecond):
	}
	close(inner.release)
	if err := <-created; err != nil {
		t.Fatal(err)
	}
	<-pulled
	inner.mu.Lock()
	defer inner.mu.Unlock()
	if inner.pulledAt.Before(inner.doneAt) {
		t.Fatal("the pull reached the engine before the creation finished")
	}
}

// Whoever can write the cache must not be able to grant admission with it:
// an entry for an unsigned digest, whether shaped like the old cache or like
// the new one with a bogus or foreign bundle, admits nothing.
func TestAdmission_ForgedCacheAdmitsNothing(t *testing.T) {
	reg := newFakeRegistry(t, true)
	key := mustKey(t)
	unsigned := reg.pushImage("lab/app", "evil", "unsigned")
	ref := reg.host() + "/lab/app:evil"
	entry := reg.host() + "/lab/app@" + unsigned
	cache := t.TempDir()

	keyset, err := keysetFingerprint([]crypto.PublicKey{&key.PublicKey})
	if err != nil {
		t.Fatal(err)
	}
	v2, _ := json.Marshal(map[string]any{"keyset": keyset, "verified": []string{entry}})
	if err := os.WriteFile(filepath.Join(cache, "verified-v2.json"), v2, 0o600); err != nil {
		t.Fatal(err)
	}
	v3, _ := json.Marshal(cacheFile{Version: 3, Admissions: map[string][][]byte{entry: {
		[]byte("not a bundle"),
		signFor(t, mustKey(t), unsigned), // a genuine bundle, by a key nobody trusts
	}}})
	if err := os.WriteFile(filepath.Join(cache, "verified-v3.json"), v3, 0o600); err != nil {
		t.Fatal(err)
	}

	inner := &fakeEngine{images: []engine.ImageInfo{{RepoTags: []string{ref}, Digest: unsigned}}}
	if _, err := wrapFor(t, inner, reg, key, ScopeCatalog, cache).CreateContainer(&models.Microservice{ImageName: ref}, "h"); err == nil {
		t.Fatal("a forged cache entry must not admit an unsigned image")
	}
	if len(inner.created) != 0 {
		t.Fatal("the engine must never be asked to create it")
	}
	if _, err := os.Stat(filepath.Join(cache, "verified-v2.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the old, unauthenticated cache must be removed")
	}
}

// Removing a key revokes what it signed, cache included.
func TestAdmission_RemovedKeyStopsAdmittingFromTheCache(t *testing.T) {
	reg := newFakeRegistry(t, true)
	oldKey, newKey := mustKey(t), mustKey(t)
	d := reg.pushImage("lab/app", "1.0", "signed")
	reg.attach("lab/app", d, signFor(t, oldKey, d), d)
	ref := reg.host() + "/lab/app:1.0"
	local := []engine.ImageInfo{{RepoTags: []string{ref}, Digest: d}}
	cache := t.TempDir()
	if _, err := wrapFor(t, &fakeEngine{images: local}, reg, oldKey, ScopeCatalog, cache).CreateContainer(&models.Microservice{ImageName: ref}, "h"); err != nil {
		t.Fatal(err)
	}
	reg.mu.Lock()
	reg.down = true
	reg.mu.Unlock()
	if _, err := wrapFor(t, &fakeEngine{images: local}, reg, newKey, ScopeCatalog, cache).CreateContainer(&models.Microservice{ImageName: ref}, "h"); err == nil {
		t.Fatal("an admission by a key no longer trusted must not survive in the cache")
	}
}

// A key scoped to one repository does not admit images in another.
func TestAdmission_KeyScopedToAnotherRepositoryDenied(t *testing.T) {
	reg := newFakeRegistry(t, true)
	vendor := mustKey(t)
	lab := reg.pushImage("lab/app", "1.0", "lab content")
	reg.attach("lab/app", lab, signFor(t, vendor, lab), lab)
	own := reg.pushImage("vendor-b/app", "1.0", "vendor content")
	reg.attach("vendor-b/app", own, signFor(t, vendor, own), own)
	fp, err := keyFingerprint(&vendor.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	w, err := Wrap(&fakeEngine{images: []engine.ImageInfo{
		{RepoTags: []string{reg.host() + "/lab/app:1.0"}, Digest: lab},
		{RepoTags: []string{reg.host() + "/vendor-b/app:1.0"}, Digest: own},
	}}, &Config{
		Keys:               []crypto.PublicKey{&vendor.PublicKey},
		KeyScopes:          map[string][]string{fp: {"vendor-b/*"}},
		InsecureRegistries: []string{reg.host()},
		HTTPClient:         reg.srv.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = w.CreateContainer(&models.Microservice{ImageName: reg.host() + "/lab/app:1.0"}, "h")
	if !errors.Is(err, ErrNoTrustedKey) {
		t.Fatalf("vendor-b's key must not admit a lab image, got %v", err)
	}

	// With another key scoped to lab/*, the repository has a trusted key, and the
	// refusal says the signature is by the wrong publisher.
	labKey := mustKey(t)
	labFP, _ := keyFingerprint(&labKey.PublicKey)
	w2, err := Wrap(&fakeEngine{images: []engine.ImageInfo{{RepoTags: []string{reg.host() + "/lab/app:1.0"}, Digest: lab}}}, &Config{
		Keys:               []crypto.PublicKey{&vendor.PublicKey, &labKey.PublicKey},
		KeyScopes:          map[string][]string{fp: {"vendor-b/*"}, labFP: {"lab/*"}},
		InsecureRegistries: []string{reg.host()},
		HTTPClient:         reg.srv.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = w2.CreateContainer(&models.Microservice{ImageName: reg.host() + "/lab/app:1.0"}, "h")
	if !errors.Is(err, ErrNoTrustedKey) || !strings.Contains(err.Error(), "not scoped to repository lab/app") {
		t.Fatalf("the refusal must name the scope, got %v", err)
	}
	if _, err := w.CreateContainer(&models.Microservice{ImageName: reg.host() + "/vendor-b/app:1.0"}, "h"); err != nil {
		t.Fatalf("vendor-b's key must admit its own repository: %v", err)
	}
}

func TestLoadKeys_ScopeFileBesideTheKey(t *testing.T) {
	dir := t.TempDir()
	scoped, open := mustKey(t), mustKey(t)
	write := func(name string, data []byte) {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("vendor-b.pub", pubPEM(t, scoped.Public()))
	write("vendor-b.scope", []byte("# vendor-b publishes here\nvendor-b/*\n\n"))
	write("lab.pub", pubPEM(t, open.Public()))
	keys, scopes, stamp, err := LoadKeys([]string{dir})
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 {
		t.Fatalf("a scope file is not a key: got %d keys", len(keys))
	}
	fp, _ := keyFingerprint(scoped.Public())
	if got := scopes[fp]; len(got) != 1 || got[0] != "vendor-b/*" {
		t.Fatalf("scopes for vendor-b: %v", got)
	}
	if len(scopes) != 1 {
		t.Fatalf("a key without a scope file is unscoped: %v", scopes)
	}

	// A scope change is a rotation.
	write("vendor-b.scope", []byte("vendor-b/other\n"))
	_, _, stamp2, err := LoadKeys([]string{dir})
	if err != nil {
		t.Fatal(err)
	}
	if stamp2 == stamp {
		t.Fatal("changing a scope must change the keyset id")
	}

	// A restriction that cannot be honoured must not become no restriction.
	write("vendor-b.scope", []byte("vendor-b/[\n"))
	if _, _, _, err := LoadKeys([]string{dir}); err == nil {
		t.Fatal("a malformed scope pattern must be an error")
	}
}

// A key source that stays unreadable is not a volume swap: once the retry is
// over the verifier trusts no key, and admits nothing, until the source reads
// again -- and admission comes back when it does.
func TestVerifier_UnreadableSourceFailsClosedAfterTheRetry(t *testing.T) {
	defer func(r time.Duration) { keyReadRetry = r }(keyReadRetry)
	keyReadRetry = 100 * time.Millisecond

	dir := t.TempDir()
	key := mustKey(t)
	src := filepath.Join(dir, "keys")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "publisher.pub"), pubPEM(t, key.Public()), 0o644); err != nil {
		t.Fatal(err)
	}
	keys, _, _, err := LoadKeys([]string{src})
	if err != nil {
		t.Fatal(err)
	}
	v, err := NewVerifier(Config{Keys: keys, KeySources: []string{src}, Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	due := func() {
		v.mu.Lock()
		v.nextCheck = time.Now().Add(-time.Second)
		v.mu.Unlock()
	}
	if err := os.Rename(src, src+".away"); err != nil {
		t.Fatal(err)
	}
	due()
	if _, changed := v.refreshKeys(); !changed {
		t.Fatal("a source still unreadable after the retry must drop the keys")
	}
	err = v.VerifyDigest(t.Context(), "registry.example/lab/app:1", "sha256:"+strings.Repeat("a", 64))
	if !errors.Is(err, ErrNoTrustedKey) {
		t.Fatalf("with no trusted key nothing is admitted, got %v", err)
	}

	if err := os.Rename(src+".away", src); err != nil {
		t.Fatal(err)
	}
	due()
	if _, changed := v.refreshKeys(); !changed {
		t.Fatal("the keys must come back when the source reads again")
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.cfg.Keys) != 1 {
		t.Fatalf("expected the key back, have %d", len(v.cfg.Keys))
	}
}

// A key source that is not there at start -- a node deprovisioned, whose
// Controller-delivered key set its cleanup removed -- does not stop the daemon:
// admission starts trusting no key, admits nothing, and takes the keys up once
// the source appears.
func TestConfigFromEnv_MissingKeySourceStartsAdmittingNothing(t *testing.T) {
	src := filepath.Join(t.TempDir(), "edgeai-publisher-keys")
	t.Setenv(EnvMode, "enforce")
	t.Setenv(EnvPublicKeys, src)
	cfg, err := ConfigFromEnv()
	if err != nil {
		t.Fatalf("a key source not there yet must not stop the daemon: %v", err)
	}
	if len(cfg.Keys) != 0 {
		t.Fatalf("expected no keys, have %d", len(cfg.Keys))
	}
	cfg.Timeout = 2 * time.Second
	v, err := NewVerifier(*cfg)
	if err != nil {
		t.Fatal(err)
	}
	err = v.VerifyDigest(t.Context(), "registry.example/lab/app:1", "sha256:"+strings.Repeat("a", 64))
	if !errors.Is(err, ErrNoTrustedKey) {
		t.Fatalf("with no key set nothing is admitted, got %v", err)
	}

	key := mustKey(t)
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "publisher.pub"), pubPEM(t, key.Public()), 0o644); err != nil {
		t.Fatal(err)
	}
	v.mu.Lock()
	v.nextCheck = time.Now().Add(-time.Second)
	v.mu.Unlock()
	if _, changed := v.refreshKeys(); !changed {
		t.Fatal("the keys must be taken up when the source appears")
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.cfg.Keys) != 1 {
		t.Fatalf("expected the delivered key, have %d", len(v.cfg.Keys))
	}
}

// Enforcement with no key source named at all is still a misconfiguration.
func TestConfigFromEnv_NoKeySourceNamedIsAnError(t *testing.T) {
	t.Setenv(EnvMode, "enforce")
	t.Setenv(EnvPublicKeys, "")
	if _, err := ConfigFromEnv(); err == nil {
		t.Fatal("enforce with no key source must be an error")
	}
}
