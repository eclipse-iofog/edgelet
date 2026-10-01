package admission

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/distribution/reference"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
	"github.com/eclipse-iofog/edgelet/pkg/imageref"
)

// admissionEngine enforces signature admission at CreateContainer.
//
// CreateContainer, not PullImage, is the enforcement point on purpose: the
// process manager falls back to a locally cached image when a pull fails, and
// skips pulling entirely for from_cache registries, so a pull-time check alone
// would be trivially bypassed. Checking the digest of the image that is about
// to run closes all three paths (fresh pull, cache fallback, from_cache).
// Consequence: an unsigned image can still be downloaded into the local store;
// it just can never be started.
type admissionEngine struct {
	engine.ContainerEngine
	v     *Verifier
	creds *credentialStore
	// refLocks serialises pulls and admissions of one image reference:
	// normalized reference -> *sync.Mutex.
	refLocks sync.Map
}

// CreatedImageReporter is implemented by engines that can say which image a
// container was actually created from, as the runtime pinned it at creation:
// the manifest or index digests of the local images it can be. Admission uses it
// to check the container it let through, not only the tag it looked at.
type CreatedImageReporter interface {
	ContainerImageDigests(containerID string) ([]string, error)
}

// Wrap returns inner unchanged when cfg is nil (admission disabled), otherwise
// a decorator that enforces admission.
func Wrap(inner engine.ContainerEngine, cfg *Config) (engine.ContainerEngine, error) {
	if cfg == nil || inner == nil {
		return inner, nil
	}
	store := &credentialStore{byHost: map[string][2]string{}}
	c := *cfg
	if c.Credentials == nil {
		c.Credentials = store.lookup
	}
	v, err := NewVerifier(c)
	if err != nil {
		return nil, err
	}
	return &admissionEngine{ContainerEngine: inner, v: v, creds: store}, nil
}

// PullImage records private-registry credentials so admission can later read
// signature bundles from the same registry, then delegates unchanged.
func (a *admissionEngine) PullImage(imageRef string, registry *models.Registry, opts *engine.PullImageOptions) error {
	defer a.lockRef(imageRef)()
	if registry != nil && !registry.IsPublic && registry.UserName != "" {
		if host := imageref.SanitizeRegistryHost(registry.URL); host != "" {
			a.creds.set(host, registry.UserName, registry.Password)
		}
	}
	return a.ContainerEngine.PullImage(imageRef, registry, opts)
}

func (a *admissionEngine) CreateContainer(ms *models.Microservice, hostname string) (string, error) {
	if ms == nil {
		return a.ContainerEngine.CreateContainer(ms, hostname)
	}
	if isPlatformWorkload(ms) && a.v.Scope() == ScopeCatalog {
		return a.ContainerEngine.CreateContainer(ms, hostname)
	}
	// Verification and creation used to be two looks at the same tag: the digest
	// verified was the one the local tag named at the time, and the runtime then
	// resolved the tag again when it created the container, so a pull or retag in
	// between ran something that was never verified. Two things
	// close it. Holding the reference's lock from verification through creation
	// keeps this daemon's own pulls from moving the tag in between. And afterwards
	// the runtime is asked which image it actually pinned: a container that is not
	// the verified digest is removed before anything starts it.
	defer a.lockRef(ms.ImageName)()
	ctx, cancel := context.WithTimeout(context.Background(), a.v.Timeout())
	defer cancel()

	digest, err := a.digestToRun(ctx, ms.ImageName)
	if err != nil {
		return "", fmt.Errorf("%w for microservice %s (%s): %w", engine.ErrAdmissionDenied, ms.MicroserviceUUID, ms.ImageName, err)
	}
	if err := a.v.VerifyDigestWith(ctx, ms.ImageName, digest, requiredCaps(ms)); err != nil {
		return "", fmt.Errorf("%w for microservice %s: %w", engine.ErrAdmissionDenied, ms.MicroserviceUUID, err)
	}
	id, err := a.ContainerEngine.CreateContainer(ms, hostname)
	if err != nil {
		return id, err
	}
	if err := a.confirmCreatedFrom(id, digest); err != nil {
		_ = a.ContainerEngine.RemoveContainer(id, true)
		return "", fmt.Errorf("%w for microservice %s: %w", engine.ErrAdmissionDenied, ms.MicroserviceUUID, err)
	}
	return id, nil
}

// confirmCreatedFrom checks that container id was created from digest. Engines
// that cannot say (docker, podman) are left to the reference lock alone.
func (a *admissionEngine) confirmCreatedFrom(id, digest string) error {
	r, ok := a.ContainerEngine.(CreatedImageReporter)
	if !ok {
		return nil
	}
	got, err := r.ContainerImageDigests(id)
	if err != nil {
		return fmt.Errorf("admission: cannot tell which image container %s was created from: %w", id, err)
	}
	for _, d := range got {
		if d == digest {
			return nil
		}
	}
	return fmt.Errorf("admission: container %s was created from %s, not from the verified %s", id, strings.Join(got, ", "), digest)
}

// lockRef locks one image reference and returns the unlock.
func (a *admissionEngine) lockRef(imageRef string) func() {
	key := strings.TrimSpace(imageRef)
	if n, err := normalizedRef(imageRef); err == nil {
		key = n
	}
	m, _ := a.refLocks.LoadOrStore(key, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// requiredCaps lists the capabilities ms asks for that only a key granted them
// may sign for. The Controller lets any application ask for the
// host network or privilege; admission is where the node decides who gets it.
func requiredCaps(ms *models.Microservice) []string {
	var caps []string
	if ms.HostNetworkMode {
		caps = append(caps, CapHostNetwork)
	}
	if ms.IsPrivileged {
		caps = append(caps, CapPrivileged)
	}
	return caps
}

// isPlatformWorkload reports whether ms is one of the platform's own workloads
// (the per-node router and NATS server, or the controller), which
// scope=catalog exempts.
//
// IsSystem alone is NOT enough: the Controller's agent microservice payload
// (agent-service.js) sends isRouter, isNats and isController but never
// isSystem, so on a real node IsSystem is always false for the router and
// NATS it deploys. The flags used here are computed by the Controller from
// its own system catalog items, not taken from user application YAML.
func isPlatformWorkload(ms *models.Microservice) bool {
	return ms.IsSystem || ms.IsRouter || ms.IsNats || ms.IsController
}

// digestToRun returns the digest of the image the runtime will actually use:
// the pinned digest if the reference has one, else the local image under the
// same normalized name, else what the registry currently resolves it to.
func (a *admissionEngine) digestToRun(ctx context.Context, imageName string) (string, error) {
	want, err := normalizedRef(imageName)
	if err != nil {
		return "", err
	}
	loc, err := ParseImageRef(imageName)
	if err != nil {
		return "", err
	}
	if loc.Digest != "" {
		return loc.Digest, nil
	}
	if imgs, listErr := a.ContainerEngine.ListImages(ctx); listErr == nil {
		for _, img := range imgs {
			for _, tag := range img.RepoTags {
				if got, e := normalizedRef(tag); e == nil && got == want {
					if strings.HasPrefix(img.Digest, "sha256:") {
						return img.Digest, nil
					}
					if strings.HasPrefix(img.ID, "sha256:") {
						return img.ID, nil
					}
				}
			}
		}
	}
	d, err := a.v.ResolveDigest(ctx, imageName)
	if err != nil {
		return "", fmt.Errorf("image not present locally and registry resolution failed: %w", err)
	}
	return d, nil
}

func normalizedRef(s string) (string, error) {
	named, err := reference.ParseNormalizedNamed(strings.TrimSpace(s))
	if err != nil {
		return "", err
	}
	return reference.TagNameOnly(named).String(), nil
}

type credentialStore struct {
	mu     sync.RWMutex
	byHost map[string][2]string
}

func (s *credentialStore) set(host, user, pass string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byHost[host] = [2]string{user, pass}
}

func (s *credentialStore) lookup(host string) (string, string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c := s.byHost[host]
	return c[0], c[1]
}

// The process manager finds optional engine capabilities by type assertion on
// the engine it holds, which is this wrapper; embedding the interface hides
// every method the interface does not declare. Forward the two it looks for,
// or rc.8's reconcile scheduler never enables the OCI spec comparison and exec
// sessions left behind are never swept.

// SetContainerSpecCompare forwards to the wrapped engine when it has the gate.
func (a *admissionEngine) SetContainerSpecCompare(allow bool) {
	if g, ok := a.ContainerEngine.(interface{ SetContainerSpecCompare(bool) }); ok {
		g.SetContainerSpecCompare(allow)
	}
}

// SweepOrphanExecSessions forwards to the wrapped engine when it can sweep.
func (a *admissionEngine) SweepOrphanExecSessions(containerID string, keepRuntimeExecIDs map[string]struct{}) error {
	if s, ok := a.ContainerEngine.(engine.ExecOrphanSweeper); ok {
		return s.SweepOrphanExecSessions(containerID, keepRuntimeExecIDs)
	}
	return nil
}
