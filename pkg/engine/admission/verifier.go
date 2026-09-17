package admission

import (
	"context"
	"crypto"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Scope selects which microservices are subject to admission.
type Scope string

const (
	// ScopeCatalog enforces admission on non-system microservices only.
	// System microservices (the NATS server and router the Controller deploys
	// to every node) are exempt, because upstream does not sign them with the
	// publisher keys this node trusts.
	ScopeCatalog Scope = "catalog"
	// ScopeAll enforces admission on every container, including system ones.
	ScopeAll Scope = "all"
)

// Environment variables that configure admission. Admission is off unless
// EDGELET_ADMISSION_MODE=enforce.
const (
	EnvMode       = "EDGELET_ADMISSION_MODE"
	EnvPublicKeys = "EDGELET_ADMISSION_PUBLIC_KEYS"
	EnvScope      = "EDGELET_ADMISSION_SCOPE"
	EnvInsecure   = "EDGELET_ADMISSION_INSECURE_REGISTRIES"
	EnvCacheDir   = "EDGELET_ADMISSION_CACHE_DIR"
	EnvTimeout    = "EDGELET_ADMISSION_TIMEOUT"

	defaultCacheDir = "/var/lib/edgelet/admission"
	defaultTimeout  = 30 * time.Second
)

// Config is the fully resolved admission configuration.
type Config struct {
	Keys               []crypto.PublicKey
	Scope              Scope
	InsecureRegistries []string
	CacheDir           string // empty disables the on-disk cache
	Timeout            time.Duration
	HTTPClient         *http.Client
	Credentials        Credentials
}

// Verifier checks cosign signatures for image digests and remembers digests it
// has already verified, on disk, so a node that restarts while cut off from its
// registry can still recreate containers it previously admitted (design doc
// section 4.3: the node keeps operating without the control plane).
type Verifier struct {
	cfg      Config
	registry *registryClient
	keysetID string

	mu       sync.Mutex
	verified map[string]bool // "host/repo@digest" -> verified under this keyset
}

// ConfigFromEnv reads admission configuration from the environment. It returns
// (nil, nil) when admission is disabled, and an error when it is enabled but
// misconfigured, so the caller can fail closed instead of silently running
// unenforced.
func ConfigFromEnv() (*Config, error) {
	mode := strings.ToLower(strings.TrimSpace(os.Getenv(EnvMode)))
	switch mode {
	case "", "disabled", "off":
		return nil, nil
	case "enforce":
	default:
		return nil, fmt.Errorf("%s=%q: must be \"enforce\" or \"disabled\"", EnvMode, mode)
	}

	var keys []crypto.PublicKey
	for _, p := range splitList(os.Getenv(EnvPublicKeys)) {
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("read admission public key %s: %w", p, err)
		}
		k, err := ParsePublicKeysPEM(data)
		if err != nil {
			return nil, fmt.Errorf("parse admission public key %s: %w", p, err)
		}
		keys = append(keys, k...)
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("%s=enforce but %s names no public keys", EnvMode, EnvPublicKeys)
	}

	scope := Scope(strings.ToLower(strings.TrimSpace(os.Getenv(EnvScope))))
	switch scope {
	case "":
		scope = ScopeCatalog
	case ScopeCatalog, ScopeAll:
	default:
		return nil, fmt.Errorf("%s=%q: must be \"catalog\" or \"all\"", EnvScope, scope)
	}

	cacheDir := defaultCacheDir
	if v, ok := os.LookupEnv(EnvCacheDir); ok {
		cacheDir = strings.TrimSpace(v)
	}

	timeout := defaultTimeout
	if v := strings.TrimSpace(os.Getenv(EnvTimeout)); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return nil, fmt.Errorf("%s=%q: must be a positive duration", EnvTimeout, v)
		}
		timeout = d
	}

	return &Config{
		Keys:               keys,
		Scope:              scope,
		InsecureRegistries: splitList(os.Getenv(EnvInsecure)),
		CacheDir:           cacheDir,
		Timeout:            timeout,
	}, nil
}

// NewVerifier builds a Verifier and loads any previously persisted admissions
// for the same trusted keyset.
func NewVerifier(cfg Config) (*Verifier, error) {
	if len(cfg.Keys) == 0 {
		return nil, errors.New("admission verifier needs at least one public key")
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultTimeout
	}
	if cfg.Scope == "" {
		cfg.Scope = ScopeCatalog
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: cfg.Timeout}
	}
	insecure := map[string]bool{}
	for _, h := range cfg.InsecureRegistries {
		insecure[h] = true
	}
	id, err := keysetFingerprint(cfg.Keys)
	if err != nil {
		return nil, err
	}
	v := &Verifier{
		cfg:      cfg,
		registry: &registryClient{http: hc, insecure: insecure, creds: cfg.Credentials},
		keysetID: id,
		verified: map[string]bool{},
	}
	v.loadCache()
	return v, nil
}

// Scope reports which microservices this verifier gates.
func (v *Verifier) Scope() Scope { return v.cfg.Scope }

// Timeout is the per-admission-decision network budget.
func (v *Verifier) Timeout() time.Duration { return v.cfg.Timeout }

// ResolveDigest resolves imageRef against its registry.
func (v *Verifier) ResolveDigest(ctx context.Context, imageRef string) (string, error) {
	loc, err := ParseImageRef(imageRef)
	if err != nil {
		return "", err
	}
	return v.registry.ResolveDigest(ctx, loc)
}

// VerifyDigest returns nil only if a trusted signature covers digest for the
// repository imageRef names. A previously admitted digest is accepted from the
// cache without contacting the registry.
func (v *Verifier) VerifyDigest(ctx context.Context, imageRef, digest string) error {
	if !strings.HasPrefix(digest, "sha256:") {
		return fmt.Errorf("admission: refusing non-sha256 digest %q for %s", digest, imageRef)
	}
	loc, err := ParseImageRef(imageRef)
	if err != nil {
		return fmt.Errorf("admission: %w", err)
	}
	// Cache per repository, not per digest: cosign stores signatures per
	// repository, so identical content pushed to an unsigned repository must
	// not inherit an admission granted to a signed one.
	key := loc.APIHost + "/" + loc.Repo + "@" + digest
	v.mu.Lock()
	cached := v.verified[key]
	v.mu.Unlock()
	if cached {
		return nil
	}
	bundles, err := v.registry.FetchBundles(ctx, loc, digest)
	if err != nil {
		return fmt.Errorf("admission: %s@%s: %w", imageRef, digest, err)
	}
	if len(bundles) == 0 {
		return fmt.Errorf("admission: %s@%s: %w", imageRef, digest, ErrNotSigned)
	}
	var lastErr error
	for _, b := range bundles {
		if lastErr = VerifyBundle(b, digest, v.cfg.Keys); lastErr == nil {
			v.remember(key)
			return nil
		}
	}
	return fmt.Errorf("admission: %s@%s: %w", imageRef, digest, lastErr)
}

type cacheFile struct {
	Keyset   string   `json:"keyset"`
	Verified []string `json:"verified"`
}

func (v *Verifier) cachePath() string {
	if v.cfg.CacheDir == "" {
		return ""
	}
	return filepath.Join(v.cfg.CacheDir, "verified-v2.json")
}

func (v *Verifier) loadCache() {
	p := v.cachePath()
	if p == "" {
		return
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var cf cacheFile
	if json.Unmarshal(data, &cf) != nil || cf.Keyset != v.keysetID {
		// A different trusted keyset invalidates every prior admission.
		return
	}
	for _, d := range cf.Verified {
		v.verified[d] = true
	}
}

func (v *Verifier) remember(key string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.verified[key] {
		return
	}
	v.verified[key] = true
	p := v.cachePath()
	if p == "" {
		return
	}
	cf := cacheFile{Keyset: v.keysetID}
	for d := range v.verified {
		cf.Verified = append(cf.Verified, d)
	}
	sort.Strings(cf.Verified)
	data, err := json.Marshal(cf)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, p)
}

func keysetFingerprint(keys []crypto.PublicKey) (string, error) {
	var ders []string
	for _, k := range keys {
		der, err := x509.MarshalPKIXPublicKey(k)
		if err != nil {
			return "", fmt.Errorf("fingerprint public key: %w", err)
		}
		ders = append(ders, hex.EncodeToString(der))
	}
	sort.Strings(ders)
	sum := sha256.Sum256([]byte(strings.Join(ders, ",")))
	return hex.EncodeToString(sum[:]), nil
}

func splitList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}
