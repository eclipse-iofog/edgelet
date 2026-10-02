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
	"io/fs"
	"net/http"
	"os"
	pathpkg "path"
	"path/filepath"
	"sort"
	"strconv"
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
	Keys []crypto.PublicKey
	// KeyScopes restricts keys to repositories: key
	// fingerprint (keyFingerprint) -> path.Match patterns over the repository
	// path, e.g. "vendor-b/*". A key with no entry is trusted for every
	// repository, which is how every key behaved before scopes existed.
	// Entries that start with "+" are not patterns but capabilities the key
	// may sign for (CapHostNetwork, CapPrivileged). A key with
	// no entry holds no capabilities.
	KeyScopes map[string][]string
	// KeySources are the files and directories Keys were read from. A
	// directory is the interesting case: it is how the Controller delivers a
	// publisher key set to a node, as a volume mount, and how it rotates one.
	// The verifier re-reads these while it runs, so a rotation does not need a
	// restart.
	KeySources         []string
	Scope              Scope
	InsecureRegistries []string
	CacheDir           string // empty disables the on-disk cache
	Timeout            time.Duration
	HTTPClient         *http.Client
	Credentials        Credentials
	// Lifecycles, when set, are the lifecycle states this node admits: a signature counts only if its signed payload
	// carries org.edgeai.lifecycle with one of them (`cosign sign -a
	// org.edgeai.lifecycle=production`). A production node refuses a version
	// signed only as "test"; empty admits any, as before.
	Lifecycles []string
	// BundleDirs hold signature bundles delivered beside the image instead of
	// fetched from the registry: for a node that
	// cannot reach a registry, the image is loaded from a transferred archive
	// and its bundles arrive the same way, or through the Controller as a
	// config-map volume. A file counts for a digest when its name contains the
	// digest's hex and it holds one bundle or a JSON array of them. Nothing in
	// such a file is trusted: each bundle is verified against the trusted keys,
	// scopes, floors and lifecycle exactly as a fetched one.
	BundleDirs []string
}

// LoadKeys reads public keys from files and directories. A directory
// contributes every *.pub, *.pem and *.crt file directly inside it, sorted by
// name, and skips dot-prefixed entries: that is exactly the shape the
// Controller materialises a secret volume mount in (the payload sits behind a
// "..data" symlink, with the keys as plain names next to it).
//
// A key file may have a scope file beside it, the same name with the extension
// ".scope" (vendor-b.pub -> vendor-b.scope): one path.Match pattern per line over
// the repository path, '#' comments allowed. Its keys then admit only
// repositories a pattern matches. The scope travels in the same secret as the
// key, so it is delivered and rotated the same way (before scopes,
// any trusted key admitted any repository, so vendor-b could sign "lab" images).
//
// The returned stamp is a fingerprint of the key material and the scopes, used
// to notice a rotation.
func LoadKeys(sources []string) ([]crypto.PublicKey, map[string][]string, string, error) {
	var keys []crypto.PublicKey
	scopes := map[string][]string{}
	addFile := func(path string) error {
		k, err := readKeyFile(path)
		if err != nil {
			return err
		}
		pats, scoped, err := readScopeFile(strings.TrimSuffix(path, filepath.Ext(path)) + ".scope")
		if err != nil {
			return err
		}
		if scoped {
			for _, key := range k {
				fp, err := keyFingerprint(key)
				if err != nil {
					return err
				}
				scopes[fp] = append(scopes[fp], pats...)
			}
		}
		keys = append(keys, k...)
		return nil
	}
	for _, src := range sources {
		info, err := os.Stat(src)
		if err != nil {
			return nil, nil, "", fmt.Errorf("read admission public key %s: %w", src, err)
		}
		if !info.IsDir() {
			if err := addFile(src); err != nil {
				return nil, nil, "", err
			}
			continue
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return nil, nil, "", fmt.Errorf("read admission public key directory %s: %w", src, err)
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			name := e.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			switch strings.ToLower(filepath.Ext(name)) {
			case ".pub", ".pem", ".crt":
				names = append(names, name)
			}
		}
		sort.Strings(names)
		for _, name := range names {
			if err := addFile(filepath.Join(src, name)); err != nil {
				return nil, nil, "", err
			}
		}
	}
	if len(keys) == 0 {
		return nil, nil, "", nil
	}
	stamp, err := keysetFingerprint(keys)
	if err != nil {
		return nil, nil, "", err
	}
	if len(scopes) > 0 {
		var lines []string
		for fp, pats := range scopes {
			lines = append(lines, fp+"="+strings.Join(pats, ","))
		}
		sort.Strings(lines)
		sum := sha256.Sum256([]byte(stamp + "|" + strings.Join(lines, ";")))
		stamp = hex.EncodeToString(sum[:])
	}
	return keys, scopes, stamp, nil
}

// readScopeFile returns the patterns of a scope file, and whether there is one.
// A scope file that exists but cannot be read, or holds a malformed pattern, is
// an error: a restriction that cannot be honoured must not become no restriction.
func readScopeFile(path string) ([]string, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read admission key scope %s: %w", path, err)
	}
	var pats []string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "+") {
			if g, ok := strings.CutPrefix(line[1:], generationFloorPrefix); ok {
				if n, err := strconv.ParseInt(g, 10, 64); err != nil || n < 0 {
					return nil, false, fmt.Errorf("admission key scope %s: bad generation floor %q", path, line)
				}
				pats = append(pats, line)
				continue
			}
			if !knownCapability(line[1:]) {
				return nil, false, fmt.Errorf("admission key scope %s: unknown capability %q", path, line)
			}
			pats = append(pats, line)
			continue
		}
		if _, err := pathpkg.Match(line, ""); err != nil {
			return nil, false, fmt.Errorf("admission key scope %s: bad pattern %q: %w", path, line, err)
		}
		pats = append(pats, line)
	}
	// An empty scope file restricts the key to nothing, which is a legitimate
	// way to park a key; it is not the same as having no scope file.
	return pats, true, nil
}

func keyFingerprint(k crypto.PublicKey) (string, error) {
	der, err := x509.MarshalPKIXPublicKey(k)
	if err != nil {
		return "", fmt.Errorf("fingerprint public key: %w", err)
	}
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:]), nil
}

// Capabilities a workload can ask for that admission reserves for keys whose
// scope grants them, as "+host-network" and "+privileged" lines in the scope
// file: an image signed by any other key is not admitted to run
// in the node's network namespace or as a privileged container, whoever the
// Controller lets ask for it.
const (
	CapHostNetwork = "host-network"
	CapPrivileged  = "privileged"
)

func knownCapability(c string) bool { return c == CapHostNetwork || c == CapPrivileged }

// Freshness without a clock: a scope line
// "+min-generation=N" makes the key's signatures count only if the signed
// payload carries org.edgeai.generation >= N (`cosign sign -a
// org.edgeai.generation=N`). Raising N in the key set the Controller delivers
// retires every older signature of that publisher fleet-wide, and a partitioned
// node with a wrong clock judges it the same way. No annotation is generation 0.
const (
	generationFloorPrefix = "min-generation="
	GenerationAnnotation  = "org.edgeai.generation"
	LifecycleAnnotation   = "org.edgeai.lifecycle"
	// EnvLifecycle lists the lifecycle states a node admits (Config.Lifecycles).
	EnvLifecycle = "EDGELET_ADMISSION_LIFECYCLE"
	// EnvBundleDirs lists directories of locally delivered bundles (Config.BundleDirs).
	EnvBundleDirs = "EDGELET_ADMISSION_BUNDLE_DIRS"
)

// ErrLifecycle: the signature is genuine but not for a lifecycle state this node admits.
var ErrLifecycle = errors.New("signature is not for a lifecycle state this node admits")

// localBundles returns the bundles in BundleDirs whose file name contains
// digest's hex. Unreadable files and directories are skipped: a bundle that
// cannot be read only means the registry is asked, as before.
func (v *Verifier) localBundles(digest string) [][]byte {
	hex := strings.TrimPrefix(digest, "sha256:")
	var out [][]byte
	for _, dir := range v.cfg.BundleDirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.Contains(e.Name(), hex) {
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				continue
			}
			var many []json.RawMessage
			if json.Unmarshal(data, &many) == nil {
				for _, b := range many {
					out = append(out, []byte(b))
				}
				continue
			}
			out = append(out, data)
		}
	}
	return out
}

func (v *Verifier) lifecycleAllows(ann map[string]string) (string, bool) {
	got := strings.TrimSpace(ann[LifecycleAnnotation])
	if len(v.cfg.Lifecycles) == 0 {
		return got, true
	}
	for _, want := range v.cfg.Lifecycles {
		if strings.EqualFold(got, want) {
			return got, true
		}
	}
	return got, false
}

// ErrStaleSignature: the signature is genuine but older than its publisher's floor.
var ErrStaleSignature = errors.New("signature is below its publisher's generation floor")

func generationFloor(entries []string) int64 {
	var floor int64
	for _, e := range entries {
		if g, ok := strings.CutPrefix(e, "+"+generationFloorPrefix); ok {
			if n, err := strconv.ParseInt(g, 10, 64); err == nil && n > floor {
				floor = n
			}
		}
	}
	return floor
}

func signedGeneration(ann map[string]string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(ann[GenerationAnnotation]), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// accept reports whether bundle b, for digest, is a signature by one of keys that
// also meets that key's generation floor. Each key is tried on its own so the
// floor applied is the one of the key that actually verified it.
func (v *Verifier) accept(b []byte, digest string, keys []crypto.PublicKey) error {
	v.mu.Lock()
	scopes := v.cfg.KeyScopes
	v.mu.Unlock()
	var stale error
	for _, k := range keys {
		ann, err := VerifyBundleAnnotations(b, digest, []crypto.PublicKey{k})
		if err != nil {
			continue
		}
		floor := generationFloor(scopes[mustFingerprint(k)])
		if gen := signedGeneration(ann); gen < floor {
			stale = fmt.Errorf("%w: signed at generation %d, the floor is %d", ErrStaleSignature, gen, floor)
			continue
		}
		if got, ok := v.lifecycleAllows(ann); !ok {
			if got == "" {
				got = "none"
			}
			stale = fmt.Errorf("%w: signed for %q, this node admits %s", ErrLifecycle, got, strings.Join(v.cfg.Lifecycles, ", "))
			continue
		}
		return nil
	}
	if stale != nil {
		return stale
	}
	return VerifyBundle(b, digest, keys)
}

// scopeGrants reports whether a scope holds every one of caps.
func scopeGrants(entries []string, caps []string) bool {
	for _, c := range caps {
		found := false
		for _, e := range entries {
			if e == "+"+c {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func scopeAllows(patterns []string, repo string) bool {
	for _, p := range patterns {
		if strings.HasPrefix(p, "+") {
			continue
		}
		if ok, _ := pathpkg.Match(p, repo); ok {
			return true
		}
	}
	return false
}

func readKeyFile(path string) ([]crypto.PublicKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read admission public key %s: %w", path, err)
	}
	k, err := ParsePublicKeysPEM(data)
	if err != nil {
		return nil, fmt.Errorf("parse admission public key %s: %w", path, err)
	}
	return k, nil
}

// Verifier checks cosign signatures for image digests and remembers digests it
// has already verified, on disk, so a node that restarts while cut off from its
// registry can still recreate containers it previously admitted (design doc
// section 4.3: the node keeps operating without the control plane).
type Verifier struct {
	cfg      Config
	registry *registryClient
	keysetID string

	mu sync.Mutex
	// verified holds, per "host/repo@digest", the signature bundles that admitted
	// it. It is evidence, not a verdict: an entry admits only while one of its
	// bundles still verifies against a key trusted, and scoped, right now.
	// It used to be a set of admitted digests, persisted with
	// nothing binding it to a signature, so whoever could write the file granted
	// admission, and a revoked key kept admitting what it had signed.
	verified  map[string][][]byte
	nextCheck time.Time // when to look at KeySources again
}

// keyReadRetry is how long a failed read of the key sources is retried before
// the verifier stops trusting the keys it last read. A volume swap is a symlink
// move, over in milliseconds; a source still unreadable after this is gone, not
// swapping. A var for the tests.
var keyReadRetry = 3 * time.Second

// ErrNoTrustedKey is returned when no trusted key is scoped to the repository.
var ErrNoTrustedKey = errors.New("no trusted publisher key covers this repository")

// keyReloadInterval bounds how often the key sources are re-read: often enough
// that a rotation takes effect in seconds, rarely enough that it costs nothing
// per container.
const keyReloadInterval = 10 * time.Second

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

	sources := splitList(os.Getenv(EnvPublicKeys))
	if len(sources) == 0 {
		return nil, fmt.Errorf("%s=enforce but %s names no public keys", EnvMode, EnvPublicKeys)
	}
	// A key source that is not there yet does not stop the daemon: it starts
	// trusting no key, so it admits nothing, and takes the keys up when the
	// source appears (refreshKeys), as it does after losing them at run time.
	// The Controller delivers the publisher key set as a secret volume, which
	// exists only on a provisioned node, and a deprovision's local cleanup
	// removes it: refusing to start then left the node with no daemon to be
	// provisioned again by (measured on node-01 and node-09).
	// A source that exists but is malformed is still an error.
	keys, scopes, _, err := LoadKeys(sources)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err != nil {
		keys, scopes = nil, nil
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
		KeyScopes:          scopes,
		KeySources:         sources,
		Scope:              scope,
		InsecureRegistries: splitList(os.Getenv(EnvInsecure)),
		CacheDir:           cacheDir,
		Timeout:            timeout,
		Lifecycles:         splitList(os.Getenv(EnvLifecycle)),
		BundleDirs:         splitList(os.Getenv(EnvBundleDirs)),
	}, nil
}

// NewVerifier builds a Verifier and loads any previously persisted admissions
// for the same trusted keyset.
func NewVerifier(cfg Config) (*Verifier, error) {
	// No keys is allowed only with sources to read them from later: the
	// verifier then admits nothing until they appear (ConfigFromEnv).
	if len(cfg.Keys) == 0 && len(cfg.KeySources) == 0 {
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
	id := ""
	if len(cfg.Keys) > 0 {
		var err error
		if id, err = keysetFingerprint(cfg.Keys); err != nil {
			return nil, err
		}
	}
	if len(cfg.KeyScopes) > 0 && len(cfg.KeySources) > 0 {
		// Same stamp LoadKeys gives, so the first reload is not a false rotation.
		if _, _, stamp, err := LoadKeys(cfg.KeySources); err == nil && stamp != "" {
			id = stamp
		}
	}
	v := &Verifier{
		cfg:       cfg,
		registry:  &registryClient{http: hc, insecure: insecure, creds: cfg.Credentials},
		keysetID:  id,
		verified:  map[string][][]byte{},
		nextCheck: time.Now().Add(keyReloadInterval),
	}
	v.loadCache()
	if cfg.CacheDir != "" {
		// The unauthenticated cache of earlier builds is never read again.
		_ = os.Remove(filepath.Join(cfg.CacheDir, "verified-v2.json"))
	}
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

// refreshKeys re-reads the key sources at most every keyReloadInterval. When
// the key set or its scopes have changed, the new ones take effect at once.
// Admissions remembered under the old set are reloaded, not trusted: each is
// re-verified against the new keys when it is next used. Returns the new keyset
// id when it changed, for the caller to log.
//
// A source that cannot be read, or reads empty, is read again for up to
// keyReadRetry. The Controller swaps a volume mount by moving a symlink, and a
// read caught mid-swap must not deny a properly signed image. A source still
// unreadable after that is not swapping, and the verifier stops trusting any key
// -- it admits nothing -- until the source reads again. It used to keep the last
// keys forever, which made revoking a key by removing it fail open.
// A first version of the fix measured a 60 s grace from the
// first failed read, but reads only happen when there is something to admit, so
// the first admission after the keys went away opened the grace and passed on
// the old keys: measured on node-04.
func (v *Verifier) refreshKeys() (string, bool) {
	if len(v.cfg.KeySources) == 0 {
		return "", false
	}
	v.mu.Lock()
	due := time.Now().After(v.nextCheck)
	if due {
		v.nextCheck = time.Now().Add(keyReloadInterval)
	}
	v.mu.Unlock()
	if !due {
		return "", false
	}
	keys, scopes, stamp, err := LoadKeys(v.cfg.KeySources)
	for deadline := time.Now().Add(keyReadRetry); (err != nil || len(keys) == 0) && time.Now().Before(deadline); {
		time.Sleep(250 * time.Millisecond)
		keys, scopes, stamp, err = LoadKeys(v.cfg.KeySources)
	}
	v.mu.Lock()
	if err != nil || len(keys) == 0 {
		defer v.mu.Unlock()
		if len(v.cfg.Keys) == 0 {
			return "", false
		}
		v.cfg.Keys = nil
		v.cfg.KeyScopes = nil
		v.keysetID = ""
		v.verified = map[string][][]byte{}
		return "", true
	}
	if stamp == v.keysetID {
		v.mu.Unlock()
		return "", false
	}
	v.cfg.Keys = keys
	v.cfg.KeyScopes = scopes
	v.keysetID = stamp
	v.verified = map[string][][]byte{}
	v.mu.Unlock()
	v.loadCache()
	return stamp, true
}

// keysFor returns the trusted keys whose scope admits repo and grants caps.
func (v *Verifier) keysFor(repo string, caps []string) []crypto.PublicKey {
	v.mu.Lock()
	defer v.mu.Unlock()
	var out []crypto.PublicKey
	for _, k := range v.cfg.Keys {
		pats, scoped := v.cfg.KeyScopes[mustFingerprint(k)]
		if scoped && !scopeAllows(pats, repo) {
			continue
		}
		if len(caps) > 0 && !scopeGrants(pats, caps) {
			continue
		}
		out = append(out, k)
	}
	return out
}

func mustFingerprint(k crypto.PublicKey) string {
	fp, err := keyFingerprint(k)
	if err != nil {
		return ""
	}
	return fp
}

// VerifyDigest returns nil only if a signature by a key trusted, and scoped to
// the repository imageRef names, covers digest. A previously admitted digest is
// accepted without contacting the registry, but only by re-verifying the
// signature it was admitted on against the keys trusted now.
func (v *Verifier) VerifyDigest(ctx context.Context, imageRef, digest string) error {
	return v.VerifyDigestWith(ctx, imageRef, digest, nil)
}

// VerifyDigestWith is VerifyDigest for a workload that asks for caps: only a
// key whose scope also grants every one of them counts.
func (v *Verifier) VerifyDigestWith(ctx context.Context, imageRef, digest string, caps []string) error {
	v.refreshKeys()
	if !strings.HasPrefix(digest, "sha256:") {
		return fmt.Errorf("admission: refusing non-sha256 digest %q for %s", digest, imageRef)
	}
	loc, err := ParseImageRef(imageRef)
	if err != nil {
		return fmt.Errorf("admission: %w", err)
	}
	trusted := v.keysFor(loc.Repo, caps)
	if len(trusted) == 0 {
		if len(caps) > 0 {
			return fmt.Errorf("admission: %s@%s: no trusted key scoped to repository %s grants %s: %w",
				imageRef, digest, loc.Repo, strings.Join(caps, ", "), ErrNoTrustedKey)
		}
		return fmt.Errorf("admission: %s@%s: repository %s: %w", imageRef, digest, loc.Repo, ErrNoTrustedKey)
	}
	// Cache per repository, not per digest: cosign stores signatures per
	// repository, so identical content pushed to an unsigned repository must
	// not inherit an admission granted to a signed one.
	key := loc.APIHost + "/" + loc.Repo + "@" + digest
	v.mu.Lock()
	cached := v.verified[key]
	v.mu.Unlock()
	for _, b := range cached {
		if v.accept(b, digest, trusted) == nil {
			return nil
		}
	}
	if len(cached) > 0 && len(caps) == 0 {
		// Nothing it was admitted on verifies any more: a key was removed or
		// rescoped, or the entry was never genuine. Ask the registry afresh.
		// (With caps, a cached bundle may just be by a key that does not grant
		// them, and still stand for the image without them.)
		v.forget(key)
	}
	local := v.localBundles(digest)
	var localErr error
	for _, b := range local {
		if localErr = v.accept(b, digest, trusted); localErr == nil {
			v.remember(key, b)
			return nil
		}
	}
	bundles, err := v.registry.FetchBundles(ctx, loc, digest)
	if err != nil {
		if len(local) > 0 {
			return fmt.Errorf("admission: %s@%s: registry unreachable (%v), and no local bundle is acceptable: %w",
				imageRef, digest, err, localErr)
		}
		return fmt.Errorf("admission: %s@%s: %w", imageRef, digest, err)
	}
	if len(bundles) == 0 {
		return fmt.Errorf("admission: %s@%s: %w", imageRef, digest, ErrNotSigned)
	}
	var lastErr error
	for _, b := range bundles {
		if lastErr = v.accept(b, digest, trusted); lastErr == nil {
			v.remember(key, b)
			return nil
		}
	}
	// A genuine signature below its publisher's floor is stale, not mis-scoped:
	// the trusted key did verify it, so the scope message below would mislead.
	if errors.Is(lastErr, ErrStaleSignature) || errors.Is(lastErr, ErrLifecycle) {
		return fmt.Errorf("admission: %s@%s: %w", imageRef, digest, lastErr)
	}
	// Say so when the signature is genuine but its key is scoped elsewhere: "no
	// valid signature" reads like a broken image, and this is a publisher signing
	// outside its namespace.
	v.mu.Lock()
	all := v.cfg.Keys
	v.mu.Unlock()
	if len(all) > len(trusted) {
		for _, b := range bundles {
			if VerifyBundle(b, digest, all) == nil {
				if len(caps) > 0 {
					return fmt.Errorf("admission: %s@%s: signed only by a publisher whose key is not scoped to repository %s with %s: %w",
						imageRef, digest, loc.Repo, strings.Join(caps, ", "), ErrNoTrustedKey)
				}
				return fmt.Errorf("admission: %s@%s: signed only by a publisher whose key is not scoped to repository %s: %w",
					imageRef, digest, loc.Repo, ErrNoTrustedKey)
			}
		}
	}
	return fmt.Errorf("admission: %s@%s: %w", imageRef, digest, lastErr)
}

// cacheFile is the persisted form of Verifier.verified. Version 3: the bundles
// themselves, so nothing in the file is taken on trust. Version 2
// was a keyset id and a list of digests.
type cacheFile struct {
	Version    int                 `json:"version"`
	Admissions map[string][][]byte `json:"admissions"`
}

func (v *Verifier) cachePath() string {
	if v.cfg.CacheDir == "" {
		return ""
	}
	return filepath.Join(v.cfg.CacheDir, "verified-v3.json")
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
	if json.Unmarshal(data, &cf) != nil || cf.Version != 3 {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	for k, bundles := range cf.Admissions {
		v.verified[k] = bundles
	}
}

func (v *Verifier) remember(key string, bundle []byte) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, b := range v.verified[key] {
		if string(b) == string(bundle) {
			return
		}
	}
	v.verified[key] = append(v.verified[key], bundle)
	v.persistLocked()
}

func (v *Verifier) forget(key string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.verified, key)
	v.persistLocked()
}

// persistLocked writes the cache; v.mu must be held.
func (v *Verifier) persistLocked() {
	p := v.cachePath()
	if p == "" {
		return
	}
	data, err := json.Marshal(cacheFile{Version: 3, Admissions: v.verified})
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
