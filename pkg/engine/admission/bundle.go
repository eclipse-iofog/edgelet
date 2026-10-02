// Package admission gates container creation on a valid cosign signature for
// the exact image digest that is about to run.
//
// Scope, deliberately narrow and stated plainly:
//
//   - Key-based signatures only (`cosign sign --key ...`). Keyless (Fulcio
//     certificates) and transparency-log inclusion proofs are NOT verified.
//   - The signature format is the sigstore bundle v0.3 with a DSSE envelope
//     wrapping an in-toto Statement v1, which is what cosign v3 writes by
//     default. The legacy cosign v1/v2 `sha256-<hex>.sig` "simple signing"
//     format is NOT supported.
//   - Bundles are discovered through the OCI 1.1 referrers API, falling back
//     to the referrers tag schema (`sha256-<hex>` tag) for registries that do
//     not implement the API.
package admission

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const (
	// BundleMediaType is the sigstore bundle media type cosign v3 attaches as an
	// OCI artifact.
	BundleMediaType = "application/vnd.dev.sigstore.bundle.v0.3+json"

	inTotoPayloadType   = "application/vnd.in-toto+json"
	inTotoStatementType = "https://in-toto.io/Statement/v1"
	cosignPredicateType = "https://sigstore.dev/cosign/sign/v1"
)

var (
	// ErrNotSigned means no signature bundle was found for the digest.
	ErrNotSigned = errors.New("image is not signed")
	// ErrNoValidSignature means bundles exist but none verifies against a
	// trusted key for this digest.
	ErrNoValidSignature = errors.New("no valid signature for image digest")
)

type sigstoreBundle struct {
	MediaType    string        `json:"mediaType"`
	DSSEEnvelope *dsseEnvelope `json:"dsseEnvelope"`
}

type dsseEnvelope struct {
	Payload     string          `json:"payload"`
	PayloadType string          `json:"payloadType"`
	Signatures  []dsseSignature `json:"signatures"`
}

type dsseSignature struct {
	Sig   string `json:"sig"`
	KeyID string `json:"keyid"`
}

type inTotoStatement struct {
	Type    string `json:"_type"`
	Subject []struct {
		Digest      map[string]string `json:"digest"`
		Annotations map[string]string `json:"annotations"`
	} `json:"subject"`
	PredicateType string `json:"predicateType"`
}

// pae is the DSSE pre-authentication encoding. The signature covers this, not
// the raw payload, so the payload type cannot be swapped after signing.
func pae(payloadType string, payload []byte) []byte {
	var b bytes.Buffer
	b.WriteString("DSSEv1 ")
	b.WriteString(strconv.Itoa(len(payloadType)))
	b.WriteByte(' ')
	b.WriteString(payloadType)
	b.WriteByte(' ')
	b.WriteString(strconv.Itoa(len(payload)))
	b.WriteByte(' ')
	b.Write(payload)
	return b.Bytes()
}

// VerifyBundle checks that raw is a sigstore bundle whose DSSE signature
// verifies against one of keys, and whose signed in-toto statement names
// digest (for example "sha256:40ba...") as a subject.
//
// The signature is checked before any field of the payload is trusted.
func VerifyBundle(raw []byte, digest string, keys []crypto.PublicKey) error {
	_, err := VerifyBundleAnnotations(raw, digest, keys)
	return err
}

// VerifyBundleAnnotations is VerifyBundle that also returns the annotations of
// the subject the signature covers (`cosign sign -a k=v`). They are inside the
// signed payload, so they are as authentic as the digest.
func VerifyBundleAnnotations(raw []byte, digest string, keys []crypto.PublicKey) (map[string]string, error) {
	if len(keys) == 0 {
		return nil, errors.New("no trusted public keys configured")
	}
	algo, hexDigest, ok := strings.Cut(digest, ":")
	if !ok || algo == "" || hexDigest == "" {
		return nil, fmt.Errorf("malformed digest %q", digest)
	}

	var b sigstoreBundle
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, fmt.Errorf("decode bundle: %w", err)
	}
	if b.MediaType != "" && b.MediaType != BundleMediaType {
		return nil, fmt.Errorf("unsupported bundle media type %q", b.MediaType)
	}
	env := b.DSSEEnvelope
	if env == nil {
		return nil, errors.New("bundle has no DSSE envelope (message-signature bundles are not supported)")
	}
	if env.PayloadType != inTotoPayloadType {
		return nil, fmt.Errorf("unsupported DSSE payload type %q", env.PayloadType)
	}
	payload, err := base64.StdEncoding.DecodeString(env.Payload)
	if err != nil {
		return nil, fmt.Errorf("decode DSSE payload: %w", err)
	}
	if len(env.Signatures) == 0 {
		return nil, errors.New("DSSE envelope carries no signatures")
	}

	msg := pae(env.PayloadType, payload)
	verified := false
	for _, s := range env.Signatures {
		sig, decErr := base64.StdEncoding.DecodeString(s.Sig)
		if decErr != nil {
			continue
		}
		for _, k := range keys {
			if verifySignature(k, msg, sig) {
				verified = true
				break
			}
		}
		if verified {
			break
		}
	}
	if !verified {
		return nil, ErrNoValidSignature
	}

	// Only now is the payload authenticated and safe to interpret.
	var st inTotoStatement
	if err := json.Unmarshal(payload, &st); err != nil {
		return nil, fmt.Errorf("decode in-toto statement: %w", err)
	}
	if st.Type != inTotoStatementType {
		return nil, fmt.Errorf("unexpected statement type %q", st.Type)
	}
	if st.PredicateType != cosignPredicateType {
		return nil, fmt.Errorf("unexpected predicate type %q", st.PredicateType)
	}
	for _, subj := range st.Subject {
		if strings.EqualFold(subj.Digest[algo], hexDigest) {
			return subj.Annotations, nil
		}
	}
	return nil, fmt.Errorf("%w: signature is valid but covers a different digest", ErrNoValidSignature)
}

func verifySignature(key crypto.PublicKey, msg, sig []byte) bool {
	switch k := key.(type) {
	case *ecdsa.PublicKey:
		switch k.Curve {
		case elliptic.P256():
			h := sha256.Sum256(msg)
			return ecdsa.VerifyASN1(k, h[:], sig)
		case elliptic.P384():
			h := sha512.Sum384(msg)
			return ecdsa.VerifyASN1(k, h[:], sig)
		case elliptic.P521():
			h := sha512.Sum512(msg)
			return ecdsa.VerifyASN1(k, h[:], sig)
		}
		return false
	case ed25519.PublicKey:
		return ed25519.Verify(k, msg, sig)
	case *rsa.PublicKey:
		h := sha256.Sum256(msg)
		return rsa.VerifyPKCS1v15(k, crypto.SHA256, h[:], sig) == nil
	}
	return false
}

// ParsePublicKeysPEM parses every PKIX "PUBLIC KEY" PEM block in data, which is
// the format `cosign generate-key-pair` writes to cosign.pub.
func ParsePublicKeysPEM(data []byte) ([]crypto.PublicKey, error) {
	var keys []crypto.PublicKey
	rest := data
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "PUBLIC KEY" {
			continue
		}
		k, err := x509.ParsePKIXPublicKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parse public key: %w", err)
		}
		keys = append(keys, k)
	}
	if len(keys) == 0 {
		return nil, errors.New("no PEM \"PUBLIC KEY\" blocks found")
	}
	return keys, nil
}
