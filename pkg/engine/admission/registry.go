package admission

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/distribution/reference"
)

const (
	mediaOCIIndex         = "application/vnd.oci.image.index.v1+json"
	mediaOCIManifest      = "application/vnd.oci.image.manifest.v1+json"
	mediaDockerManifest   = "application/vnd.docker.distribution.manifest.v2+json"
	mediaDockerList       = "application/vnd.docker.distribution.manifest.list.v2+json"
	maxManifestBytes      = 4 << 20
	maxBundleBytes        = 1 << 20
	maxReferrersToInspect = 32
)

// Same Accept set containerd's resolver sends, so a tag resolves to the same
// digest here as it does when the engine pulls it (index for multi-arch).
var resolveAccept = strings.Join([]string{mediaOCIIndex, mediaDockerList, mediaOCIManifest, mediaDockerManifest}, ", ")

// ImageLocation is a parsed image reference addressed against a registry API.
type ImageLocation struct {
	APIHost string // e.g. "registry-1.docker.io" or "10.150.90.1:5000"
	Repo    string // e.g. "library/busybox"
	Tag     string
	Digest  string // "sha256:..." when the reference is digest-pinned
}

// ParseImageRef normalizes an image reference the way the Docker/containerd
// tooling does (implicit docker.io, implicit :latest).
func ParseImageRef(ref string) (ImageLocation, error) {
	named, err := reference.ParseNormalizedNamed(strings.TrimSpace(ref))
	if err != nil {
		return ImageLocation{}, fmt.Errorf("parse image reference %q: %w", ref, err)
	}
	named = reference.TagNameOnly(named)
	loc := ImageLocation{APIHost: reference.Domain(named), Repo: reference.Path(named)}
	if loc.APIHost == "docker.io" {
		loc.APIHost = "registry-1.docker.io"
	}
	if t, ok := named.(reference.Tagged); ok {
		loc.Tag = t.Tag()
	}
	if d, ok := named.(reference.Digested); ok {
		loc.Digest = d.Digest().String()
	}
	return loc, nil
}

// Credentials returns basic-auth credentials for a registry host, or empty
// strings for anonymous access.
type Credentials func(host string) (user, pass string)

type registryClient struct {
	http     *http.Client
	insecure map[string]bool // hosts spoken to over plain HTTP
	creds    Credentials
}

func (r *registryClient) baseURL(host string) string {
	if r.insecure[host] {
		return "http://" + host
	}
	return "https://" + host
}

// ResolveDigest returns the manifest (or index) digest a reference points at.
func (r *registryClient) ResolveDigest(ctx context.Context, loc ImageLocation) (string, error) {
	if loc.Digest != "" {
		return loc.Digest, nil
	}
	u := fmt.Sprintf("%s/v2/%s/manifests/%s", r.baseURL(loc.APIHost), loc.Repo, url.PathEscape(loc.Tag))
	resp, err := r.do(ctx, http.MethodHead, u, loc, resolveAccept)
	if err == nil {
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			if d := resp.Header.Get("Docker-Content-Digest"); strings.HasPrefix(d, "sha256:") {
				return d, nil
			}
		}
	}
	// Some registries omit the header on HEAD: fetch and hash the body.
	body, _, err := r.getBlobLike(ctx, u, loc, resolveAccept, maxManifestBytes)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(body)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

type ociDescriptor struct {
	MediaType    string `json:"mediaType"`
	Digest       string `json:"digest"`
	Size         int64  `json:"size"`
	ArtifactType string `json:"artifactType"`
}

type ociIndex struct {
	Manifests []ociDescriptor `json:"manifests"`
}

type ociArtifactManifest struct {
	ArtifactType string          `json:"artifactType"`
	Config       ociDescriptor   `json:"config"`
	Layers       []ociDescriptor `json:"layers"`
	Subject      *ociDescriptor  `json:"subject"`
}

// FetchBundles returns every sigstore bundle attached to digest in loc.Repo.
// Registry content is integrity-checked against its declared digests, and a
// bundle whose artifact manifest names a different subject is discarded.
func (r *registryClient) FetchBundles(ctx context.Context, loc ImageLocation, digest string) ([][]byte, error) {
	idx, err := r.fetchReferrers(ctx, loc, digest)
	if err != nil {
		return nil, err
	}
	var bundles [][]byte
	inspected := 0
	for _, desc := range idx.Manifests {
		if desc.ArtifactType != BundleMediaType {
			continue
		}
		if inspected++; inspected > maxReferrersToInspect {
			break
		}
		mu := fmt.Sprintf("%s/v2/%s/manifests/%s", r.baseURL(loc.APIHost), loc.Repo, desc.Digest)
		mbody, _, err := r.getBlobLike(ctx, mu, loc, mediaOCIManifest, maxManifestBytes)
		if err != nil {
			continue
		}
		if !digestMatches(mbody, desc.Digest) {
			continue
		}
		var m ociArtifactManifest
		if json.Unmarshal(mbody, &m) != nil {
			continue
		}
		if m.Subject == nil || m.Subject.Digest != digest {
			continue
		}
		for _, layer := range m.Layers {
			if layer.MediaType != BundleMediaType {
				continue
			}
			bu := fmt.Sprintf("%s/v2/%s/blobs/%s", r.baseURL(loc.APIHost), loc.Repo, layer.Digest)
			bbody, _, err := r.getBlobLike(ctx, bu, loc, "", maxBundleBytes)
			if err != nil || !digestMatches(bbody, layer.Digest) {
				continue
			}
			bundles = append(bundles, bbody)
		}
	}
	return bundles, nil
}

func (r *registryClient) fetchReferrers(ctx context.Context, loc ImageLocation, digest string) (ociIndex, error) {
	var idx ociIndex
	// 1) OCI 1.1 referrers API.
	api := fmt.Sprintf("%s/v2/%s/referrers/%s?artifactType=%s",
		r.baseURL(loc.APIHost), loc.Repo, digest, url.QueryEscape(BundleMediaType))
	if body, status, err := r.getBlobLike(ctx, api, loc, mediaOCIIndex, maxManifestBytes); err == nil && status == http.StatusOK {
		if json.Unmarshal(body, &idx) == nil {
			return idx, nil
		}
	}
	// 2) Referrers tag schema fallback: tag "sha256-<hex>".
	tag := strings.Replace(digest, ":", "-", 1)
	fallback := fmt.Sprintf("%s/v2/%s/manifests/%s", r.baseURL(loc.APIHost), loc.Repo, tag)
	body, status, err := r.getBlobLike(ctx, fallback, loc, mediaOCIIndex, maxManifestBytes)
	if status == http.StatusNotFound {
		return ociIndex{}, nil
	}
	if err != nil {
		return ociIndex{}, fmt.Errorf("fetch referrers for %s: %w", digest, err)
	}
	if err := json.Unmarshal(body, &idx); err != nil {
		return ociIndex{}, fmt.Errorf("decode referrers index: %w", err)
	}
	return idx, nil
}

func digestMatches(body []byte, digest string) bool {
	algo, want, ok := strings.Cut(digest, ":")
	if !ok || algo != "sha256" {
		return false
	}
	sum := sha256.Sum256(body)
	return strings.EqualFold(hex.EncodeToString(sum[:]), want)
}

// getBlobLike performs a GET and returns the body (size-limited) and status.
// A non-2xx status is returned alongside a non-nil error.
func (r *registryClient) getBlobLike(ctx context.Context, u string, loc ImageLocation, accept string, limit int64) ([]byte, int, error) {
	resp, err := r.do(ctx, http.MethodGet, u, loc, accept)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, resp.StatusCode, fmt.Errorf("GET %s: %s", u, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if int64(len(body)) > limit {
		return nil, resp.StatusCode, fmt.Errorf("GET %s: response exceeds %d bytes", u, limit)
	}
	return body, resp.StatusCode, nil
}

// do sends a request and answers a single 401 challenge (Bearer token or Basic).
func (r *registryClient) do(ctx context.Context, method, u string, loc ImageLocation, accept string) (*http.Response, error) {
	send := func(auth string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, method, u, nil)
		if err != nil {
			return nil, err
		}
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		return r.http.Do(req)
	}
	resp, err := send("")
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return resp, err
	}
	challenge := resp.Header.Get("WWW-Authenticate")
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()

	user, pass := "", ""
	if r.creds != nil {
		user, pass = r.creds(loc.APIHost)
	}
	scheme, params := parseChallenge(challenge)
	switch strings.ToLower(scheme) {
	case "basic":
		if user == "" {
			return nil, errors.New("registry requires basic auth but no credentials are configured")
		}
		req, _ := http.NewRequestWithContext(ctx, method, u, nil)
		req.SetBasicAuth(user, pass)
		return send(req.Header.Get("Authorization"))
	case "bearer":
		token, err := r.fetchToken(ctx, params, user, pass)
		if err != nil {
			return nil, err
		}
		return send("Bearer " + token)
	}
	return nil, fmt.Errorf("unsupported registry auth challenge %q", challenge)
}

func (r *registryClient) fetchToken(ctx context.Context, params map[string]string, user, pass string) (string, error) {
	realm := params["realm"]
	if realm == "" {
		return "", errors.New("bearer challenge without realm")
	}
	tu, err := url.Parse(realm)
	if err != nil {
		return "", err
	}
	q := tu.Query()
	if s := params["service"]; s != "" {
		q.Set("service", s)
	}
	if s := params["scope"]; s != "" {
		q.Set("scope", s)
	}
	tu.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, tu.String(), nil)
	if err != nil {
		return "", err
	}
	if user != "" {
		req.SetBasicAuth(user, pass)
	}
	resp, err := r.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("token endpoint: %s", resp.Status)
	}
	var tok struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&tok); err != nil {
		return "", err
	}
	if tok.Token != "" {
		return tok.Token, nil
	}
	if tok.AccessToken != "" {
		return tok.AccessToken, nil
	}
	return "", errors.New("token endpoint returned no token")
}

// parseChallenge parses `Bearer realm="...",service="...",scope="..."`.
func parseChallenge(h string) (string, map[string]string) {
	scheme, rest, _ := strings.Cut(strings.TrimSpace(h), " ")
	params := map[string]string{}
	for len(rest) > 0 {
		rest = strings.TrimLeft(rest, " ,")
		key, after, ok := strings.Cut(rest, "=")
		if !ok {
			break
		}
		var val string
		if strings.HasPrefix(after, `"`) {
			end := strings.Index(after[1:], `"`)
			if end < 0 {
				break
			}
			val, rest = after[1:1+end], after[2+end:]
		} else {
			val, rest, _ = strings.Cut(after, ",")
		}
		params[strings.ToLower(strings.TrimSpace(key))] = val
	}
	return scheme, params
}
