package imageref

import "strings"

// FromCacheRegistry reports whether registryURL is the special from_cache sentinel.
func FromCacheRegistry(registryURL string) bool {
	return strings.EqualFold(strings.TrimSpace(registryURL), "from_cache")
}

// MatchParamsOptional returns registryURL and fromCache for image match/lookup.
// An empty registryURL uses fromCache=true (cache/drift lookup semantics).
func MatchParamsOptional(registryURL string) (url string, fromCache bool) {
	url = strings.TrimSpace(registryURL)
	if url == "" {
		return "", true
	}
	return url, FromCacheRegistry(url)
}

// ResolveForRegistry resolves pull and lookup refs for imageName against registryURL.
// fromCache mirrors pull vs from_cache registry behavior used across process manager.
func ResolveForRegistry(imageName, registryURL string) (pullRef string, lookup []string, fromCache bool) {
	url, fromCache := MatchParamsOptional(registryURL)
	pullRef, lookup = Resolve(imageName, url, fromCache)
	return pullRef, lookup, fromCache
}

// MatchSource reports whether source, the pull ref that a container was created for, is
// still the pull ref of imageName. A change of the registry is a change of the image, so
// the registry is not applied to source. Without a host, source is a local or Docker Hub name.
func MatchSource(source, imageName, registryURL string) bool {
	pullRef, _, _ := ResolveForRegistry(imageName, registryURL)
	return Match(source, pullRef, "", true)
}

// defaultPort is the port of a registry host without a port.
const defaultPort = ":443"

// InRegistry reports whether an engine pulls imageRef from the registry at registryURL.
// An image without a host is pulled from Docker Hub.
func InRegistry(imageRef, registryURL string) bool {
	host, _ := splitHost(strings.TrimSpace(imageRef))
	if host == "" {
		host = dockerHubHost
	}
	registry := SanitizeRegistryHost(registryURL)
	return strings.EqualFold(strings.TrimSuffix(host, defaultPort), strings.TrimSuffix(registry, defaultPort))
}
