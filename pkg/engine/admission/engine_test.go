package admission

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
)

// --- fake OCI registry ---------------------------------------------------

type fakeRegistry struct {
	mu           sync.Mutex
	srv          *httptest.Server
	tags         map[string]string // "repo:tag" -> digest
	blobs        map[string][]byte // digest -> bytes (manifests and blobs)
	referrers    map[string][]ociDescriptor
	referrersAPI bool
	down         bool
	hits         int
}

func newFakeRegistry(t *testing.T, referrersAPI bool) *fakeRegistry {
	t.Helper()
	r := &fakeRegistry{
		tags:         map[string]string{},
		blobs:        map[string][]byte{},
		referrers:    map[string][]ociDescriptor{},
		referrersAPI: referrersAPI,
	}
	r.srv = httptest.NewServer(http.HandlerFunc(r.serve))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *fakeRegistry) host() string { return strings.TrimPrefix(r.srv.URL, "http://") }

func digestOf(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

func (r *fakeRegistry) put(b []byte) string {
	d := digestOf(b)
	r.blobs[d] = b
	return d
}

// pushImage stores an image manifest under repo:tag and returns its digest.
func (r *fakeRegistry) pushImage(repo, tag, content string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, _ := json.Marshal(map[string]any{"schemaVersion": 2, "mediaType": mediaOCIManifest, "annotations": map[string]string{"c": content}})
	d := r.put(m)
	r.tags[repo+":"+tag] = d
	return d
}

// attach stores a bundle as a referrer of subject, exactly as cosign v3 lays
// it out (artifact manifest with subject + bundle layer, plus the
// sha256-<hex> fallback tag index).
func (r *fakeRegistry) attach(repo, subject string, bundle []byte, declaredSubject string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	bd := r.put(bundle)
	am, _ := json.Marshal(ociArtifactManifest{
		ArtifactType: BundleMediaType,
		Layers:       []ociDescriptor{{MediaType: BundleMediaType, Digest: bd, Size: int64(len(bundle))}},
		Subject:      &ociDescriptor{MediaType: mediaOCIManifest, Digest: declaredSubject},
	})
	amd := r.put(am)
	// Referrers are scoped per repository, as in real registries.
	rk := repo + "@" + subject
	r.referrers[rk] = append(r.referrers[rk], ociDescriptor{MediaType: mediaOCIManifest, Digest: amd, ArtifactType: BundleMediaType})
	idx, _ := json.Marshal(ociIndex{Manifests: r.referrers[rk]})
	r.tags[repo+":"+strings.Replace(subject, ":", "-", 1)] = r.put(idx)
}

func (r *fakeRegistry) serve(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hits++
	if r.down {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	path := strings.TrimPrefix(req.URL.Path, "/v2/")
	switch {
	case strings.Contains(path, "/referrers/"):
		if !r.referrersAPI {
			http.NotFound(w, req)
			return
		}
		repo, subject, _ := strings.Cut(path, "/referrers/")
		idx, _ := json.Marshal(ociIndex{Manifests: r.referrers[repo+"@"+subject]})
		w.Header().Set("Content-Type", mediaOCIIndex)
		_, _ = w.Write(idx)
	case strings.Contains(path, "/manifests/"):
		repo, ref, _ := strings.Cut(path, "/manifests/")
		d := ref
		if !strings.HasPrefix(ref, "sha256:") {
			d = r.tags[repo+":"+ref]
		}
		b, ok := r.blobs[d]
		if !ok {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Docker-Content-Digest", d)
		if req.Method == http.MethodHead {
			return
		}
		_, _ = w.Write(b)
	case strings.Contains(path, "/blobs/"):
		_, d, _ := strings.Cut(path, "/blobs/")
		b, ok := r.blobs[d]
		if !ok {
			http.NotFound(w, req)
			return
		}
		_, _ = w.Write(b)
	default:
		http.NotFound(w, req)
	}
}

func signFor(t *testing.T, k *ecdsa.PrivateKey, digest string) []byte {
	t.Helper()
	return signedBundle(t, k, statementJSON(strings.TrimPrefix(digest, "sha256:"), cosignPredicateType))
}

// --- fake container engine -------------------------------------------------

type fakeEngine struct {
	engine.ContainerEngine // nil: any unexpected call panics
	images                 []engine.ImageInfo
	created                []string
}

func (f *fakeEngine) CreateContainer(ms *models.Microservice, _ string) (string, error) {
	f.created = append(f.created, ms.ImageName)
	return "cid", nil
}

func (f *fakeEngine) ListImages(context.Context) ([]engine.ImageInfo, error) { return f.images, nil }

func (f *fakeEngine) PullImage(string, *models.Registry, *engine.PullImageOptions) error { return nil }

func wrapFor(t *testing.T, inner engine.ContainerEngine, reg *fakeRegistry, key *ecdsa.PrivateKey, scope Scope, cacheDir string) engine.ContainerEngine {
	t.Helper()
	w, err := Wrap(inner, &Config{
		Keys:               []crypto.PublicKey{&key.PublicKey},
		Scope:              scope,
		InsecureRegistries: []string{reg.host()},
		CacheDir:           cacheDir,
		HTTPClient:         reg.srv.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// --- tests -----------------------------------------------------------------

func TestParseImageRef(t *testing.T) {
	cases := []struct{ in, host, repo, tag, digest string }{
		{"busybox", "registry-1.docker.io", "library/busybox", "latest", ""},
		{"10.150.90.1:5000/lab/app:1.0", "10.150.90.1:5000", "lab/app", "1.0", ""},
		{"ghcr.io/o/r@sha256:" + strings.Repeat("e", 64), "ghcr.io", "o/r", "", "sha256:" + strings.Repeat("e", 64)},
	}
	for _, c := range cases {
		loc, err := ParseImageRef(c.in)
		if err != nil {
			t.Fatalf("%s: %v", c.in, err)
		}
		if loc.APIHost != c.host || loc.Repo != c.repo || loc.Tag != c.tag || loc.Digest != c.digest {
			t.Errorf("%s: got %+v", c.in, loc)
		}
	}
}

func TestAdmission_SignedImageAdmitted_BothReferrerDiscoveryPaths(t *testing.T) {
	for _, api := range []bool{true, false} {
		reg := newFakeRegistry(t, api)
		key := mustKey(t)
		d := reg.pushImage("lab/app", "1.0", "signed")
		reg.attach("lab/app", d, signFor(t, key, d), d)

		inner := &fakeEngine{}
		eng := wrapFor(t, inner, reg, key, ScopeCatalog, "")
		ms := &models.Microservice{MicroserviceUUID: "m1", ImageName: reg.host() + "/lab/app:1.0"}
		if _, err := eng.CreateContainer(ms, "h"); err != nil {
			t.Fatalf("referrersAPI=%v: signed image should be admitted: %v", api, err)
		}
		if len(inner.created) != 1 {
			t.Fatalf("referrersAPI=%v: inner CreateContainer should run once", api)
		}
	}
}

func TestAdmission_UnsignedImageDenied_InnerNeverCalled(t *testing.T) {
	reg := newFakeRegistry(t, false)
	key := mustKey(t)
	reg.pushImage("lab/app", "1.0", "unsigned")
	inner := &fakeEngine{}
	eng := wrapFor(t, inner, reg, key, ScopeCatalog, "")

	_, err := eng.CreateContainer(&models.Microservice{MicroserviceUUID: "m1", ImageName: reg.host() + "/lab/app:1.0"}, "h")
	if !errors.Is(err, ErrNotSigned) {
		t.Fatalf("want ErrNotSigned, got %v", err)
	}
	if len(inner.created) != 0 {
		t.Fatal("an unsigned image must never reach the runtime")
	}
}

func TestAdmission_SignedByUntrustedKeyDenied(t *testing.T) {
	reg := newFakeRegistry(t, true)
	trusted, attacker := mustKey(t), mustKey(t)
	d := reg.pushImage("lab/app", "1.0", "x")
	reg.attach("lab/app", d, signFor(t, attacker, d), d)
	inner := &fakeEngine{}
	eng := wrapFor(t, inner, reg, trusted, ScopeCatalog, "")
	_, err := eng.CreateContainer(&models.Microservice{ImageName: reg.host() + "/lab/app:1.0"}, "h")
	if !errors.Is(err, ErrNoValidSignature) || len(inner.created) != 0 {
		t.Fatalf("want ErrNoValidSignature and no create, got err=%v created=%d", err, len(inner.created))
	}
}

// The cache-fallback bypass: the registry tag now points at a signed image, but
// the runtime would start a stale unsigned image cached locally under the same
// tag. Admission must judge the local digest, not the registry's.
func TestAdmission_StaleUnsignedLocalImageDeniedEvenIfRegistryTagIsSigned(t *testing.T) {
	reg := newFakeRegistry(t, true)
	key := mustKey(t)
	signed := reg.pushImage("lab/app", "1.0", "signed")
	reg.attach("lab/app", signed, signFor(t, key, signed), signed)
	stale := digestOf([]byte("stale unsigned local image"))

	ref := reg.host() + "/lab/app:1.0"
	inner := &fakeEngine{images: []engine.ImageInfo{{RepoTags: []string{ref}, Digest: stale}}}
	eng := wrapFor(t, inner, reg, key, ScopeCatalog, "")
	if _, err := eng.CreateContainer(&models.Microservice{ImageName: ref}, "h"); err == nil {
		t.Fatal("a stale unsigned local image must be denied even when the registry tag is signed")
	}
	if len(inner.created) != 0 {
		t.Fatal("inner CreateContainer must not run")
	}
}

// The reverse: the tag was moved in the registry to an unsigned image, but the
// locally present (and therefore actually executed) image is the signed one.
func TestAdmission_LocalSignedImageAdmittedEvenIfRegistryTagMoved(t *testing.T) {
	reg := newFakeRegistry(t, true)
	key := mustKey(t)
	signed := reg.pushImage("lab/app", "1.0", "signed")
	reg.attach("lab/app", signed, signFor(t, key, signed), signed)
	reg.pushImage("lab/app", "1.0", "moved to unsigned") // tag now points elsewhere

	ref := reg.host() + "/lab/app:1.0"
	inner := &fakeEngine{images: []engine.ImageInfo{{RepoTags: []string{ref}, Digest: signed}}}
	eng := wrapFor(t, inner, reg, key, ScopeCatalog, "")
	if _, err := eng.CreateContainer(&models.Microservice{ImageName: ref}, "h"); err != nil {
		t.Fatalf("the locally present signed digest is what runs and should be admitted: %v", err)
	}
}

func TestAdmission_BundleWithMismatchedSubjectIgnored(t *testing.T) {
	reg := newFakeRegistry(t, true)
	key := mustKey(t)
	d := reg.pushImage("lab/app", "1.0", "x")
	other := digestOf([]byte("other"))
	// A valid signature over d, but the artifact manifest claims another subject.
	reg.attach("lab/app", d, signFor(t, key, d), other)
	eng := wrapFor(t, &fakeEngine{}, reg, key, ScopeCatalog, "")
	if _, err := eng.CreateContainer(&models.Microservice{ImageName: reg.host() + "/lab/app:1.0"}, "h"); !errors.Is(err, ErrNotSigned) {
		t.Fatalf("want ErrNotSigned when the only referrer names a different subject, got %v", err)
	}
}

// The shapes below are what a real node receives: the Controller sends
// isRouter / isNats / isController for its own workloads and never isSystem
// (caught on a real node, where scope=catalog denied the router and NATS).
func TestAdmission_SystemMicroserviceScope(t *testing.T) {
	reg := newFakeRegistry(t, true)
	key := mustKey(t)
	reg.pushImage("iofog/nats", "1", "unsigned system image")
	img := reg.host() + "/iofog/nats:1"
	platform := map[string]*models.Microservice{
		"router":     {ImageName: img, IsRouter: true},
		"nats":       {ImageName: img, IsNats: true},
		"controller": {ImageName: img, IsController: true},
		"isSystem":   {ImageName: img, IsSystem: true},
	}
	for name, ms := range platform {
		catalog := &fakeEngine{}
		if _, err := wrapFor(t, catalog, reg, key, ScopeCatalog, "").CreateContainer(ms, "h"); err != nil || len(catalog.created) != 1 {
			t.Fatalf("%s: scope=catalog must not gate platform workloads: err=%v", name, err)
		}
		all := &fakeEngine{}
		if _, err := wrapFor(t, all, reg, key, ScopeAll, "").CreateContainer(ms, "h"); err == nil || len(all.created) != 0 {
			t.Fatalf("%s: scope=all must gate platform workloads too", name)
		}
	}
	// A user workload with none of the flags stays gated under scope=catalog.
	user := &fakeEngine{}
	if _, err := wrapFor(t, user, reg, key, ScopeCatalog, "").CreateContainer(&models.Microservice{ImageName: img}, "h"); err == nil || len(user.created) != 0 {
		t.Fatal("scope=catalog must still gate a workload with no platform flags")
	}
}

// Section 4.3 autonomy: a node that restarts while its registry is unreachable
// must still be able to recreate containers it already admitted.
func TestAdmission_PersistedAdmissionSurvivesRestartWhileRegistryDown(t *testing.T) {
	reg := newFakeRegistry(t, true)
	key := mustKey(t)
	d := reg.pushImage("lab/app", "1.0", "signed")
	reg.attach("lab/app", d, signFor(t, key, d), d)
	ref := reg.host() + "/lab/app:1.0"
	local := []engine.ImageInfo{{RepoTags: []string{ref}, Digest: d}}
	cache := t.TempDir()

	if _, err := wrapFor(t, &fakeEngine{images: local}, reg, key, ScopeCatalog, cache).CreateContainer(&models.Microservice{ImageName: ref}, "h"); err != nil {
		t.Fatalf("first admission while online: %v", err)
	}

	reg.mu.Lock()
	reg.down = true
	reg.mu.Unlock()

	restarted := &fakeEngine{images: local}
	if _, err := wrapFor(t, restarted, reg, key, ScopeCatalog, cache).CreateContainer(&models.Microservice{ImageName: ref}, "h"); err != nil {
		t.Fatalf("a previously admitted digest must be admitted offline after restart: %v", err)
	}

	// Rotating to a different trusted keyset invalidates prior admissions.
	rotated := &fakeEngine{images: local}
	if _, err := wrapFor(t, rotated, reg, mustKey(t), ScopeCatalog, cache).CreateContainer(&models.Microservice{ImageName: ref}, "h"); err == nil {
		t.Fatal("a cache written under a different keyset must not admit anything")
	}
}

func TestWrap_DisabledReturnsInnerUnchanged(t *testing.T) {
	inner := &fakeEngine{}
	got, err := Wrap(inner, nil)
	if err != nil || got != engine.ContainerEngine(inner) {
		t.Fatal("Wrap with nil config must return the inner engine itself")
	}
}

func TestConfigFromEnv(t *testing.T) {
	t.Setenv(EnvMode, "")
	if c, err := ConfigFromEnv(); c != nil || err != nil {
		t.Fatalf("unset mode must mean disabled, got %v %v", c, err)
	}
	t.Setenv(EnvMode, "enforce")
	t.Setenv(EnvPublicKeys, "")
	if _, err := ConfigFromEnv(); err == nil {
		t.Fatal("enforce without keys must be an error so the caller fails closed")
	}
	t.Setenv(EnvMode, "enforcing-typo")
	if _, err := ConfigFromEnv(); err == nil {
		t.Fatal("an unrecognized mode must be an error, not silently disabled")
	}
	t.Setenv(EnvMode, "enforce")
	t.Setenv(EnvPublicKeys, "testdata/cosign.pub")
	t.Setenv(EnvScope, "")
	c, err := ConfigFromEnv()
	if err != nil || len(c.Keys) != 1 || c.Scope != ScopeCatalog {
		t.Fatalf("valid enforce config: got %+v, %v", c, err)
	}
}

// cosign stores signatures per repository. The same bytes pushed to a second,
// unsigned repository must not be admitted just because the signed repository
// was admitted first (in memory or from the on-disk cache).
func TestAdmission_SameDigestInUnsignedRepoNotInheritedFromSignedRepo(t *testing.T) {
	reg := newFakeRegistry(t, true)
	key := mustKey(t)
	signed := reg.pushImage("lab/app-signed", "1.0", "identical bytes")
	unsigned := reg.pushImage("lab/app-unsigned", "1.0", "identical bytes")
	if signed != unsigned {
		t.Fatal("test setup: both repositories must hold the identical digest")
	}
	reg.attach("lab/app-signed", signed, signFor(t, key, signed), signed)
	cache := t.TempDir()

	inner := &fakeEngine{}
	eng := wrapFor(t, inner, reg, key, ScopeCatalog, cache)
	if _, err := eng.CreateContainer(&models.Microservice{ImageName: reg.host() + "/lab/app-signed:1.0"}, "h"); err != nil {
		t.Fatalf("signed repository should be admitted: %v", err)
	}
	if _, err := eng.CreateContainer(&models.Microservice{ImageName: reg.host() + "/lab/app-unsigned:1.0"}, "h"); !errors.Is(err, ErrNotSigned) {
		t.Fatalf("same digest in an unsigned repository must be denied (same instance), got %v", err)
	}
	restarted := wrapFor(t, &fakeEngine{}, reg, key, ScopeCatalog, cache)
	if _, err := restarted.CreateContainer(&models.Microservice{ImageName: reg.host() + "/lab/app-unsigned:1.0"}, "h"); !errors.Is(err, ErrNotSigned) {
		t.Fatalf("same digest in an unsigned repository must be denied (from disk cache), got %v", err)
	}
}
