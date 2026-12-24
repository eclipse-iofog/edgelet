package imageref

import (
	"slices"
	"testing"
)

func TestSanitizeRegistryHost(t *testing.T) {
	tests := map[string]string{
		"https://docker.io/":            "docker.io",
		"http://registry.local:5000/v2": "registry.local:5000",
		"registry.example.com/ns/path":  "registry.example.com",
		"  ghcr.io  ":                   "ghcr.io",
		"from_cache":                    "from_cache",
		"":                              "",
		"https://index.docker.io/v1/":   "docker.io",
		"registry-1.docker.io":          "docker.io",
	}
	for in, want := range tests {
		if got := SanitizeRegistryHost(in); got != want {
			t.Fatalf("SanitizeRegistryHost(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestResolvePublicShortRef(t *testing.T) {
	pullRef, lookup := Resolve("natsio/nats-box:latest", "https://docker.io/", false)
	if pullRef != "docker.io/natsio/nats-box:latest" {
		t.Fatalf("unexpected pullRef: %s", pullRef)
	}
	if len(lookup) < 2 {
		t.Fatalf("expected lookup aliases, got %v", lookup)
	}
}

func TestResolveFromCacheDoesNotMutatePullRef(t *testing.T) {
	pullRef, lookup := Resolve("natsio/nats-box:latest", "from_cache", true)
	if pullRef != "natsio/nats-box:latest" {
		t.Fatalf("from_cache should keep pullRef unchanged, got %s", pullRef)
	}
	foundDockerAlias := false
	for _, v := range lookup {
		if v == "docker.io/natsio/nats-box:latest" {
			foundDockerAlias = true
			break
		}
	}
	if !foundDockerAlias {
		t.Fatalf("expected docker.io alias in lookup candidates, got %v", lookup)
	}
}

func TestResolveKeepsQualifiedRef(t *testing.T) {
	pullRef, _ := Resolve("ghcr.io/datasance/nats:2.12.4", "docker.io", false)
	if pullRef != "ghcr.io/datasance/nats:2.12.4" {
		t.Fatalf("qualified ref should remain unchanged, got %s", pullRef)
	}
}

func TestMatchDockerHubShortAndQualified(t *testing.T) {
	if !Match(
		"emirhandurmus/controller:3.8.0-beta.1",
		"docker.io/emirhandurmus/controller:3.8.0-beta.1",
		"docker.io",
		false,
	) {
		t.Fatal("expected docker hub short and qualified refs to match")
	}
}

func TestMatchPrivateRegistryDoesNotMatchDockerHubAlias(t *testing.T) {
	if Match("myapp:1.0", "docker.io/myapp:1.0", "registry.local:5000", false) {
		t.Fatal("private registry hostless ref must not match docker.io alias")
	}
}

func TestResolveDockerHubFullyQualifiedIncludesShortAlias(t *testing.T) {
	_, lookup := Resolve("docker.io/library/alpine:3.19", "from_cache", true)
	foundShort := false
	for _, v := range lookup {
		if v == "alpine:3.19" {
			foundShort = true
			break
		}
	}
	if !foundShort {
		t.Fatalf("expected short docker hub alias alpine:3.19 in lookup, got %v", lookup)
	}
}

func TestResolvePullRef(t *testing.T) {
	for _, tt := range []struct{ image, registry, want string }{
		{"alpine:3", "docker.io", "docker.io/library/alpine:3"},
		{"library/alpine:3", "https://index.docker.io/v1/", "docker.io/library/alpine:3"},
		{"org/app:1", "index.docker.io", "docker.io/org/app:1"},
		{"index.docker.io/library/alpine:3", "quay.io", "docker.io/library/alpine:3"},
		{"docker.io/alpine:3", "docker.io", "docker.io/library/alpine:3"},
		{"alpine@sha256:ab", "docker.io", "docker.io/library/alpine@sha256:ab"},
		{"org/app:1@sha256:ab", "docker.io", "docker.io/org/app@sha256:ab"},
		{"registry.local:5000/app:1@sha256:ab", "docker.io", "registry.local:5000/app@sha256:ab"},
		{"alpine:3", "https://Docker.io", "docker.io/library/alpine:3"},
		{"app:1", "registry.local:5000", "registry.local:5000/app:1"},
	} {
		pullRef, lookup := Resolve(tt.image, tt.registry, false)
		if pullRef != tt.want || lookup[0] != tt.want {
			t.Errorf("Resolve(%s, %s) = %s, lookup %v, want %s first", tt.image, tt.registry, pullRef, lookup, tt.want)
		}
	}
}

// Docker lists an official image under its short name only.
func TestResolveOfficialImageIncludesShortName(t *testing.T) {
	for _, image := range []string{"alpine:3", "library/alpine:3", "docker.io/library/alpine:3", "index.docker.io/library/alpine:3"} {
		_, lookup := Resolve(image, "index.docker.io", false)
		if !slices.Contains(lookup, "alpine:3") {
			t.Errorf("%s: no short name in %v", image, lookup)
		}
	}
}
