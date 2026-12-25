package imageref

import (
	"slices"
	"strings"
)

const (
	dockerHubHost = "docker.io"
	// dockerHubLibrary is the namespace of official Docker Hub images.
	dockerHubLibrary = "library/"
)

// canonicalHost returns docker.io for every host name of Docker Hub.
func canonicalHost(host string) string {
	switch strings.ToLower(host) {
	case dockerHubHost, "index.docker.io", "registry-1.docker.io":
		return dockerHubHost
	}
	return host
}

// SanitizeRegistryHost normalizes a registry URL-like value to a plain host[:port].
// Docker Hub is always docker.io.
// Examples:
//   - https://docker.io/ -> docker.io
//   - http://registry.local:5000/v2 -> registry.local:5000
//   - https://index.docker.io/v1/ -> docker.io
func SanitizeRegistryHost(raw string) string {
	return canonicalHost(registryHost(raw))
}

func registryHost(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	s = strings.TrimSuffix(s, "/")
	// Registry URL may include path parts; image refs need only host[:port].
	if idx := strings.Index(s, "/"); idx >= 0 {
		s = s[:idx]
	}
	return strings.TrimSpace(s)
}

// HasRegistryHost returns true when imageRef already contains an explicit registry host.
// Docker reference heuristic: first component before '/' is considered a host
// when it contains '.' or ':' or equals localhost.
func HasRegistryHost(imageRef string) bool {
	ref := strings.TrimSpace(imageRef)
	if ref == "" {
		return false
	}
	slash := strings.Index(ref, "/")
	if slash < 0 {
		return false
	}
	first := ref[:slash]
	return strings.Contains(first, ".") || strings.Contains(first, ":") || first == "localhost"
}

// Resolve returns pull and lookup references for an image.
//   - fromCache=true never mutates the returned pull ref (it is not used for pulling)
//   - lookup refs include safe aliases to improve local cache matching. The first ones are
//     preferred: with a registry, that is the image of this registry.
func Resolve(imageRef, registryURL string, fromCache bool) (string, []string) {
	orig := strings.TrimSpace(imageRef)
	if orig == "" {
		return "", []string{}
	}
	host := SanitizeRegistryHost(registryURL)
	if FromCacheRegistry(host) {
		host = ""
	}
	refHost, path := splitHost(orig)
	path = dropTagOfDigest(path)

	pullRef := orig
	switch {
	case fromCache:
	case refHost != "":
		pullRef = qualify(refHost, path)
	case host != "":
		pullRef = qualify(host, path)
	}

	lookup := make([]string, 0, 12)
	add := func(v string) {
		if !slices.Contains(lookup, v) {
			lookup = append(lookup, v)
		}
		if !strings.Contains(v, "@") && !hasTag(v) && !slices.Contains(lookup, v+":latest") {
			lookup = append(lookup, v+":latest")
		}
	}

	add(pullRef)
	if refHost == "" {
		add(path)
		if host != "" {
			add(host + "/" + path)
		}
	} else {
		add(refHost + "/" + path)
	}
	// Safe Docker Hub aliases. Docker lists official images under short names (alpine:3.19)
	// even when the manifest uses the fully qualified ref (docker.io/library/alpine:3.19).
	if refHost == "" || refHost == dockerHubHost {
		short := path
		if name := strings.TrimPrefix(path, dockerHubLibrary); singleComponentRepo(name) {
			short = name
			add(dockerHubHost + "/" + dockerHubLibrary + name)
			add(dockerHubLibrary + name)
		}
		add(dockerHubHost + "/" + short)
		add(short)
	}

	return pullRef, lookup
}

// splitHost splits an image reference into its registry host, if it has one, and the rest.
func splitHost(ref string) (host, path string) {
	if !HasRegistryHost(ref) {
		return "", ref
	}
	host, path, _ = strings.Cut(ref, "/")
	return canonicalHost(host), path
}

// dropTagOfDigest returns name@digest for name:tag@digest. The digest decides, and engines
// list and find such an image without the tag.
func dropTagOfDigest(path string) string {
	name, digest, found := strings.Cut(path, "@")
	if !found {
		return path
	}
	if hasTag(name) {
		name = name[:strings.LastIndex(name, ":")]
	}
	return name + "@" + digest
}

// qualify puts the registry host in front. Docker Hub has official images only under library/.
func qualify(host, path string) string {
	if host == dockerHubHost && singleComponentRepo(path) {
		path = dockerHubLibrary + path
	}
	return host + "/" + path
}

// Match reports whether two image refs refer to the same image when resolved
// against registryURL. fromCache mirrors launch/pull behavior for from_cache registries.
func Match(a, b, registryURL string, fromCache bool) bool {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == "" || b == "" {
		return false
	}
	if strings.EqualFold(a, b) {
		return true
	}
	pullA, aliasesA := Resolve(a, registryURL, fromCache)
	pullB, aliasesB := Resolve(b, registryURL, fromCache)
	if pullA != "" && pullA == pullB {
		return true
	}
	host := SanitizeRegistryHost(registryURL)
	if !fromCache && host != "" && host != dockerHubHost {
		aliasesA = qualifiedRegistryAliases(aliasesA, host)
		aliasesB = qualifiedRegistryAliases(aliasesB, host)
	}
	for _, la := range aliasesA {
		for _, lb := range aliasesB {
			if la == lb {
				return true
			}
		}
	}
	return false
}

func qualifiedRegistryAliases(aliases []string, host string) []string {
	prefix := host + "/"
	out := make([]string, 0, len(aliases))
	for _, alias := range aliases {
		if HasRegistryHost(alias) && strings.HasPrefix(alias, prefix) {
			out = append(out, alias)
		}
	}
	return out
}

func hasTag(ref string) bool {
	// tag is defined on the last path component.
	last := ref
	if idx := strings.LastIndex(last, "/"); idx >= 0 {
		last = last[idx+1:]
	}
	return strings.Contains(last, ":")
}

func singleComponentRepo(ref string) bool {
	if idx := strings.Index(ref, "@"); idx >= 0 {
		ref = ref[:idx]
	}
	// remove tag from last component for slash counting
	if hasTag(ref) {
		if idx := strings.LastIndex(ref, ":"); idx >= 0 {
			ref = ref[:idx]
		}
	}
	return !strings.Contains(ref, "/")
}
