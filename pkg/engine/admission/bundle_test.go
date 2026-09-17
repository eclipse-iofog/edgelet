package admission

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"strings"
	"testing"
)

// Produced by cosign v3.1.3 (`cosign sign --key cosign.key --use-signing-config=false
// --tlog-upload=false`) against a real registry, then saved verbatim. This test
// is what proves the verifier accepts what cosign actually emits, rather than
// only agreeing with bundles this package built for itself.
const realCosignDigest = "sha256:40baa8cf363d964fe2a44bfc560923d008a6e284fde13d8984ad3bafe9c55f3c"

func loadRealFixture(t *testing.T) ([]byte, []crypto.PublicKey) {
	t.Helper()
	raw, err := os.ReadFile("testdata/cosign-v3-bundle.json")
	if err != nil {
		t.Fatal(err)
	}
	pub, err := os.ReadFile("testdata/cosign.pub")
	if err != nil {
		t.Fatal(err)
	}
	keys, err := ParsePublicKeysPEM(pub)
	if err != nil {
		t.Fatal(err)
	}
	return raw, keys
}

func TestVerifyBundle_RealCosignV3Bundle(t *testing.T) {
	raw, keys := loadRealFixture(t)
	if err := VerifyBundle(raw, realCosignDigest, keys); err != nil {
		t.Fatalf("real cosign v3 bundle should verify: %v", err)
	}
}

func TestVerifyBundle_RealBundleWrongDigest(t *testing.T) {
	raw, keys := loadRealFixture(t)
	other := "sha256:" + strings.Repeat("a", 64)
	err := VerifyBundle(raw, other, keys)
	if !errors.Is(err, ErrNoValidSignature) {
		t.Fatalf("want ErrNoValidSignature for a digest the bundle does not cover, got %v", err)
	}
}

func TestVerifyBundle_RealBundleUntrustedKey(t *testing.T) {
	raw, _ := loadRealFixture(t)
	stranger := mustKey(t)
	err := VerifyBundle(raw, realCosignDigest, []crypto.PublicKey{&stranger.PublicKey})
	if !errors.Is(err, ErrNoValidSignature) {
		t.Fatalf("want ErrNoValidSignature for an untrusted key, got %v", err)
	}
}

func TestVerifyBundle_TamperedPayloadRejected(t *testing.T) {
	raw, keys := loadRealFixture(t)
	var b map[string]any
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatal(err)
	}
	env := b["dsseEnvelope"].(map[string]any)
	// Rewrite the signed statement to name a different image, keep the signature.
	forged := statementJSON(strings.Repeat("b", 64), cosignPredicateType)
	env["payload"] = base64.StdEncoding.EncodeToString(forged)
	tampered, _ := json.Marshal(b)

	err := VerifyBundle(tampered, "sha256:"+strings.Repeat("b", 64), keys)
	if !errors.Is(err, ErrNoValidSignature) {
		t.Fatalf("a payload changed after signing must not verify, got %v", err)
	}
}

func TestVerifyBundle_PayloadTypeSwapRejected(t *testing.T) {
	raw, keys := loadRealFixture(t)
	swapped := strings.Replace(string(raw), inTotoPayloadType, "application/json", 1)
	if err := VerifyBundle([]byte(swapped), realCosignDigest, keys); err == nil {
		t.Fatal("changing payloadType must fail verification")
	}
}

func TestVerifyBundle_WrongPredicateRejected(t *testing.T) {
	k := mustKey(t)
	hexD := strings.Repeat("c", 64)
	raw := signedBundle(t, k, statementJSON(hexD, "https://example.com/not-cosign"))
	err := VerifyBundle(raw, "sha256:"+hexD, []crypto.PublicKey{&k.PublicKey})
	if err == nil || !strings.Contains(err.Error(), "predicate") {
		t.Fatalf("want predicate type rejection, got %v", err)
	}
}

func TestVerifyBundle_AnyTrustedKeyAccepted(t *testing.T) {
	signer, other := mustKey(t), mustKey(t)
	hexD := strings.Repeat("d", 64)
	raw := signedBundle(t, signer, statementJSON(hexD, cosignPredicateType))
	keys := []crypto.PublicKey{&other.PublicKey, &signer.PublicKey}
	if err := VerifyBundle(raw, "sha256:"+hexD, keys); err != nil {
		t.Fatalf("a bundle signed by any configured key should verify: %v", err)
	}
}

func TestVerifyBundle_NoKeys(t *testing.T) {
	raw, _ := loadRealFixture(t)
	if err := VerifyBundle(raw, realCosignDigest, nil); err == nil {
		t.Fatal("verification with no trusted keys must fail")
	}
}

func TestParsePublicKeysPEM(t *testing.T) {
	if _, err := ParsePublicKeysPEM([]byte("not pem")); err == nil {
		t.Fatal("want error for non-PEM input")
	}
	a, b := mustKey(t), mustKey(t)
	data := append(pubPEM(t, &a.PublicKey), pubPEM(t, &b.PublicKey)...)
	keys, err := ParsePublicKeysPEM(data)
	if err != nil || len(keys) != 2 {
		t.Fatalf("want 2 keys from 2 PEM blocks, got %d (%v)", len(keys), err)
	}
}

// --- helpers shared by the package's tests ---

func mustKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func pubPEM(t *testing.T, k crypto.PublicKey) []byte {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
}

func statementJSON(hexDigest, predicateType string) []byte {
	st := map[string]any{
		"_type":         inTotoStatementType,
		"subject":       []any{map[string]any{"digest": map[string]string{"sha256": hexDigest}}},
		"predicateType": predicateType,
		"predicate":     map[string]any{},
	}
	b, _ := json.Marshal(st)
	return b
}

// signedBundle builds a bundle the same way cosign does: ECDSA-P256/SHA-256
// over the DSSE PAE of the in-toto payload.
func signedBundle(t *testing.T, k *ecdsa.PrivateKey, payload []byte) []byte {
	t.Helper()
	h := sha256.Sum256(pae(inTotoPayloadType, payload))
	sig, err := ecdsa.SignASN1(rand.Reader, k, h[:])
	if err != nil {
		t.Fatal(err)
	}
	b := map[string]any{
		"mediaType": BundleMediaType,
		"dsseEnvelope": map[string]any{
			"payload":     base64.StdEncoding.EncodeToString(payload),
			"payloadType": inTotoPayloadType,
			"signatures":  []any{map[string]string{"sig": base64.StdEncoding.EncodeToString(sig)}},
		},
	}
	out, _ := json.Marshal(b)
	return out
}
