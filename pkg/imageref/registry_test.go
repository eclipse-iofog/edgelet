package imageref

import "testing"

func TestFromCacheRegistry(t *testing.T) {
	if !FromCacheRegistry("from_cache") {
		t.Fatal("expected from_cache sentinel")
	}
	if FromCacheRegistry("quay.io") {
		t.Fatal("quay.io is not from_cache")
	}
}

func TestMatchParamsOptional_EmptyUsesFromCache(t *testing.T) {
	url, fromCache := MatchParamsOptional("")
	if url != "" || !fromCache {
		t.Fatalf("empty registry: url=%q fromCache=%v", url, fromCache)
	}
}

func TestMatchParamsOptional_QuayRegistry(t *testing.T) {
	url, fromCache := MatchParamsOptional("quay.io")
	if url != "quay.io" || fromCache {
		t.Fatalf("quay: url=%q fromCache=%v", url, fromCache)
	}
}

func TestResolveForRegistry_QuayInjectsHost(t *testing.T) {
	pullRef, lookup, fromCache := ResolveForRegistry("org/app:v1", "quay.io")
	if fromCache {
		t.Fatal("quay registry should not use from_cache pull semantics")
	}
	if pullRef != "quay.io/org/app:v1" {
		t.Fatalf("pullRef=%q", pullRef)
	}
	found := false
	for _, ref := range lookup {
		if ref == "quay.io/org/app:v1" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected quay qualified alias in lookup, got %v", lookup)
	}
}

func TestResolveForRegistry_FromCacheKeepsShortPullRef(t *testing.T) {
	pullRef, _, fromCache := ResolveForRegistry("org/app:v1", "from_cache")
	if !fromCache {
		t.Fatal("expected from_cache semantics")
	}
	if pullRef != "org/app:v1" {
		t.Fatalf("from_cache pullRef=%q want org/app:v1", pullRef)
	}
}

func TestMatchSource(t *testing.T) {
	for _, tt := range []struct {
		source, image, registry string
		want                    bool
	}{
		{"docker.io/library/alpine:3", "alpine:3", "docker.io", true},
		{"docker.io/library/alpine:3", "library/alpine:3", "https://Index.Docker.io/v1/", true},
		{"registry.local:5000/org/app:1", "org/app:1", "registry.local:5000", true},
		{"registry.local:5000/org/app:1", "org/app:1", "docker.io", false},
		{"registry.local:5000/org/app:1", "org/app:1", "from_cache", false},
		{"docker.io/org/app:1", "org/app:1", "registry.local:5000", false},
		{"org/app:1", "org/app:1", "from_cache", true},
		{"org/app:1", "org/app:1", "", true},
		{"org/app:1", "org/app:1", "registry.local:5000", false},
		{"docker.io/org/app@sha256:ab", "org/app:1@sha256:ab", "docker.io", true},
		{"docker.io/org/app@sha256:ab", "org/app:1@sha256:cd", "docker.io", false},
	} {
		if got := MatchSource(tt.source, tt.image, tt.registry); got != tt.want {
			t.Errorf("MatchSource(%s, %s, %s) = %v, want %v", tt.source, tt.image, tt.registry, got, tt.want)
		}
	}
}

func TestInRegistry(t *testing.T) {
	for _, tt := range []struct {
		image, registry string
		want            bool
	}{
		{"registry.local:5000/org/app:1", "https://registry.local:5000/v2/", true},
		{"Registry.Local/org/app:1", "registry.local", true},
		{"registry.local:5000/org/app:1", "registry.local", false},
		{"registry.local/org/app:1", "https://registry.local:443", true},
		{"registry.local:443/org/app:1", "registry.local", true},
		{"other.local/org/app:1", "registry.local", false},
		{"other.local/registry.local/app:1", "registry.local", false},
		{"org/app:1", "registry.local", false},
		{"org/app:1", "docker.io", true},
		{"docker.io/library/alpine:3", "https://index.docker.io/v1/", true},
		{"index.docker.io/org/app:1", "docker.io", true},
		{"ghcr.io/org/app:1", "docker.io", false},
		{"registry.local/org/app@sha256:ab", "registry.local", true},
		{"org/app:1", "", false},
		{"org/app:1", "from_cache", false},
	} {
		if got := InRegistry(tt.image, tt.registry); got != tt.want {
			t.Errorf("InRegistry(%s, %s) = %v, want %v", tt.image, tt.registry, got, tt.want)
		}
	}
}
