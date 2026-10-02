package admission

import (
	"crypto"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
)

func signWith(t *testing.T, k *ecdsa.PrivateKey, digest string, ann map[string]string) []byte {
	t.Helper()
	subj := map[string]any{"digest": map[string]string{"sha256": strings.TrimPrefix(digest, "sha256:")}, "annotations": ann}
	st, _ := json.Marshal(map[string]any{"_type": inTotoStatementType, "subject": []any{subj},
		"predicateType": cosignPredicateType, "predicate": map[string]any{}})
	return signedBundle(t, k, st)
}

// A production node admits only versions signed for production.
func TestAdmission_LifecycleOnAProductionNode(t *testing.T) {
	reg := newFakeRegistry(t, true)
	k := mustKey(t)
	prod := reg.pushImage("lab/app", "1.0", "released")
	reg.attach("lab/app", prod, signWith(t, k, prod, map[string]string{LifecycleAnnotation: "production"}), prod)
	test := reg.pushImage("lab/app", "1.1", "in test")
	reg.attach("lab/app", test, signWith(t, k, test, map[string]string{LifecycleAnnotation: "test"}), test)
	bare := reg.pushImage("lab/app", "0.9", "no state")
	reg.attach("lab/app", bare, signFor(t, k, bare), bare)
	images := []engine.ImageInfo{
		{RepoTags: []string{reg.host() + "/lab/app:1.0"}, Digest: prod},
		{RepoTags: []string{reg.host() + "/lab/app:1.1"}, Digest: test},
		{RepoTags: []string{reg.host() + "/lab/app:0.9"}, Digest: bare},
	}
	node := func(lifecycles ...string) engine.ContainerEngine {
		w, err := Wrap(&fakeEngine{images: images}, &Config{
			Keys: []crypto.PublicKey{&k.PublicKey}, Lifecycles: lifecycles,
			InsecureRegistries: []string{reg.host()}, HTTPClient: reg.srv.Client(),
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
	production, testing_, open := node("production"), node("test", "production"), node()
	if err := run(production, "1.0"); err != nil {
		t.Fatalf("a production version on a production node: %v", err)
	}
	for _, tag := range []string{"1.1", "0.9"} {
		if err := run(production, tag); !errors.Is(err, ErrLifecycle) {
			t.Fatalf("%s must be refused on a production node, got %v", tag, err)
		}
	}
	if err := run(production, "1.1"); err == nil || !strings.Contains(err.Error(), `signed for "test"`) {
		t.Fatalf("the refusal must name the state, got %v", err)
	}
	for _, tag := range []string{"1.0", "1.1"} {
		if err := run(testing_, tag); err != nil {
			t.Fatalf("a test node admits %s: %v", tag, err)
		}
	}
	for _, tag := range []string{"1.0", "1.1", "0.9"} {
		if err := run(open, tag); err != nil {
			t.Fatalf("with no lifecycle set every state is admitted (%s): %v", tag, err)
		}
	}
}
