package admission

import (
	"crypto"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
)

// signAtGeneration is `cosign sign -a org.edgeai.generation=<gen>`: the annotation
// sits on the subject, inside the signed payload.
func signAtGeneration(t *testing.T, k *ecdsa.PrivateKey, digest, gen string) []byte {
	t.Helper()
	subj := map[string]any{"digest": map[string]string{"sha256": strings.TrimPrefix(digest, "sha256:")}}
	if gen != "" {
		subj["annotations"] = map[string]string{GenerationAnnotation: gen}
	}
	st, _ := json.Marshal(map[string]any{
		"_type": inTotoStatementType, "subject": []any{subj},
		"predicateType": cosignPredicateType, "predicate": map[string]any{},
	})
	return signedBundle(t, k, st)
}

// A publisher's generation floor retires its older signatures, with no clock
// involved.
func TestAdmission_GenerationFloorRetiresOlderSignatures(t *testing.T) {
	reg := newFakeRegistry(t, true)
	k := mustKey(t)
	old := reg.pushImage("lab/app", "1.0", "old content")
	reg.attach("lab/app", old, signAtGeneration(t, k, old, "3"), old)
	cur := reg.pushImage("lab/app", "1.1", "current content")
	reg.attach("lab/app", cur, signAtGeneration(t, k, cur, "5"), cur)
	none := reg.pushImage("lab/app", "0.9", "unannotated content")
	reg.attach("lab/app", none, signFor(t, k, none), none)
	fp, _ := keyFingerprint(&k.PublicKey)
	images := []engine.ImageInfo{
		{RepoTags: []string{reg.host() + "/lab/app:1.0"}, Digest: old},
		{RepoTags: []string{reg.host() + "/lab/app:1.1"}, Digest: cur},
		{RepoTags: []string{reg.host() + "/lab/app:0.9"}, Digest: none},
	}
	wrap := func(scope []string) engine.ContainerEngine {
		w, err := Wrap(&fakeEngine{images: images}, &Config{
			Keys:               []crypto.PublicKey{&k.PublicKey},
			KeyScopes:          map[string][]string{fp: scope},
			InsecureRegistries: []string{reg.host()},
			HTTPClient:         reg.srv.Client(),
		})
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	run := func(w engine.ContainerEngine, tag string) error {
		_, err := w.CreateContainer(&models.Microservice{ImageName: reg.host() + "/lab/app:" + tag}, "h")
		return err
	}

	// No floor: everything this publisher signed is honoured, annotated or not.
	open := wrap([]string{"lab/*"})
	for _, tag := range []string{"0.9", "1.0", "1.1"} {
		if err := run(open, tag); err != nil {
			t.Fatalf("without a floor %s must run: %v", tag, err)
		}
	}

	// Floor 5: the generation-3 and unannotated signatures are retired.
	floored := wrap([]string{"lab/*", "+min-generation=5"})
	if err := run(floored, "1.1"); err != nil {
		t.Fatalf("generation 5 meets the floor: %v", err)
	}
	for _, tag := range []string{"1.0", "0.9"} {
		err := run(floored, tag)
		if !errors.Is(err, ErrStaleSignature) {
			t.Fatalf("%s must be refused as stale, got %v", tag, err)
		}
	}
	if err := run(floored, "1.0"); err == nil || !strings.Contains(err.Error(), "generation 3, the floor is 5") {
		t.Fatalf("the refusal must name both generations, got %v", err)
	}
}

func TestLoadKeys_GenerationFloorLine(t *testing.T) {
	dir := t.TempDir()
	k := mustKey(t)
	if err := os.WriteFile(filepath.Join(dir, "lab.pub"), pubPEM(t, k.Public()), 0o644); err != nil {
		t.Fatal(err)
	}
	scope := filepath.Join(dir, "lab.scope")
	if err := os.WriteFile(scope, []byte("lab/*\n+min-generation=7\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, scopes, _, err := LoadKeys([]string{dir})
	if err != nil {
		t.Fatal(err)
	}
	fp, _ := keyFingerprint(k.Public())
	if got := generationFloor(scopes[fp]); got != 7 {
		t.Fatalf("floor: got %d", got)
	}
	if !scopeAllows(scopes[fp], "lab/app") || scopeAllows(scopes[fp], "+min-generation=7") {
		t.Fatalf("a floor line is not a pattern: %v", scopes[fp])
	}
	for _, bad := range []string{"+min-generation=-1", "+min-generation=x", "+min-generation="} {
		if err := os.WriteFile(scope, []byte("lab/*\n"+bad+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := LoadKeys([]string{dir}); err == nil {
			t.Fatalf("%q must be refused", bad)
		}
	}
}

// With another publisher's key in the set, a stale signature is still reported
// as stale, not as signed by a publisher scoped elsewhere (found in the lab:
// signature-freshness, 20261002T004502Z).
func TestAdmission_StaleIsNotReportedAsMisScoped(t *testing.T) {
	reg := newFakeRegistry(t, true)
	pub, other := mustKey(t), mustKey(t)
	d := reg.pushImage("lab/probe", "1", "probe")
	reg.attach("lab/probe", d, signAtGeneration(t, pub, d, "1"), d)
	fp, _ := keyFingerprint(&pub.PublicKey)
	ofp, _ := keyFingerprint(&other.PublicKey)
	w, err := Wrap(&fakeEngine{images: []engine.ImageInfo{{RepoTags: []string{reg.host() + "/lab/probe:1"}, Digest: d}}}, &Config{
		Keys:               []crypto.PublicKey{&pub.PublicKey, &other.PublicKey},
		KeyScopes:          map[string][]string{fp: {"lab/probe", "+min-generation=2"}, ofp: {"vendor/*"}},
		InsecureRegistries: []string{reg.host()},
		HTTPClient:         reg.srv.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = w.CreateContainer(&models.Microservice{ImageName: reg.host() + "/lab/probe:1"}, "h")
	if !errors.Is(err, ErrStaleSignature) || strings.Contains(err.Error(), "not scoped") {
		t.Fatalf("want a stale refusal, got %v", err)
	}
}
