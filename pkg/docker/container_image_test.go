package docker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/containerapply"
	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/pkg/imageref"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/image"
	mobyclient "github.com/moby/moby/client"
)

// inspectClient returns a client whose engine reports one container for every ID.
func inspectClient(t *testing.T, inspect container.InspectResponse) *Client {
	t.Helper()
	return jsonClient(t, inspect)
}

// jsonClient returns a client whose engine gives the same answer to every request.
func jsonClient(t *testing.T, answer any) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.HasSuffix(r.URL.Path, "/json") {
			w.Header().Set("Api-Version", "1.44")
			return
		}
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	cli, err := mobyclient.New(mobyclient.WithHost("tcp://" + strings.TrimPrefix(server.URL, "http://")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	return &Client{client: cli, ctx: context.Background()}
}

// createdContainer is a running container that this version created from image.
func createdContainer(imageName string) container.InspectResponse {
	return createdContainerFrom(imageName, "", "")
}

func createdContainerFrom(imageName, local, source string) container.InspectResponse {
	ms := models.NewMicroservice("ms-image", imageName)
	ms.RunImage, ms.SourceImage = local, source
	ms.HostNetworkMode = true
	cfg := &container.Config{Image: ms.ContainerImage()}
	hostConfig := &container.HostConfig{NetworkMode: "host"}
	applyWorkloadCreateConfig(cfg, hostConfig, ms, "")
	return container.InspectResponse{ID: "cid", Config: cfg, HostConfig: hostConfig}
}

func TestAreMicroserviceAndContainerEqualComparesImage(t *testing.T) {
	const digest = "@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const otherDigest = "@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	for _, tt := range []struct {
		name, created, desired, registry string
		want                             bool
	}{
		{"same", "ghcr.io/org/app:1", "ghcr.io/org/app:1", "docker.io", true},
		{"new tag", "docker.io/org/app:1", "org/app:2", "docker.io", false},
		{"new repository", "docker.io/org/app:1", "org/other:1", "docker.io", false},
		{"new digest", "org/app" + digest, "org/app" + otherDigest, "docker.io", false},
		{"same digest", "docker.io/org/app" + digest, "org/app" + digest, "docker.io", true},
		{"registry prefix", "docker.io/org/app:1", "org/app:1", "docker.io", true},
		{"official image", "alpine:3.19", "docker.io/library/alpine:3.19", "from_cache", true},
		{"no tag", "org/app:latest", "org/app", "docker.io", true},
		{"private registry", "registry.local:5000/app:1", "app:1", "https://registry.local:5000/v2", true},
		{"other registry", "registry.local:5000/app:1", "app:1", "docker.io", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ms := models.NewMicroservice("ms-image", tt.desired)
			ms.HostNetworkMode = true
			registry := &models.Registry{URL: tt.registry}
			c := inspectClient(t, createdContainer(tt.created))
			if got := c.AreMicroserviceAndContainerEqual("cid", ms, registry); got != tt.want {
				t.Fatalf("created from %s, desired %s: equal = %v, want %v", tt.created, tt.desired, got, tt.want)
			}
		})
	}
}

// An upgrade must not recreate containers, and neither must a registry that is not loaded.
func TestAreMicroserviceAndContainerEqualWithoutLabelOrRegistry(t *testing.T) {
	ms := models.NewMicroservice("ms-image", "org/app:1")
	ms.HostNetworkMode = true

	created := createdContainer("registry.local/org/app:1")
	if !inspectClient(t, created).AreMicroserviceAndContainerEqual("cid", ms, nil) {
		t.Fatal("container must stay when the registry is unknown")
	}
	delete(created.Config.Labels, containerapply.LabelImage)
	created.Config.Image = "localhost/org/app:1"
	if !inspectClient(t, created).AreMicroserviceAndContainerEqual("cid", ms, &models.Registry{URL: "docker.io"}) {
		t.Fatal("container of an earlier version must stay")
	}
}

// Every local name that Edgelet creates a container from must match afterwards, or the
// container would be recreated again and again. That includes the Docker Hub names that are
// used when a private registry is offline.
func TestImageMatchesAfterCreate(t *testing.T) {
	for _, registry := range []string{"docker.io", "https://docker.io/", "https://index.docker.io/v1/", "quay.io", "registry.local:5000", "from_cache"} {
		for _, name := range []string{"app", "app:1", "library/app:1", "org/app", "org/app:1", "ghcr.io/org/app:1", "docker.io/library/app:1", "docker.io/org/app:1", "index.docker.io/org/app:1", "localhost/app:1"} {
			pullRef, localRefs, _ := imageref.ResolveForRegistry(name, registry)
			ms := models.NewMicroservice("ms-image", name)
			for _, local := range localRefs {
				created := createdContainerFrom(name, local, pullRef)
				if !isImageEqual(created, ms, &models.Registry{URL: registry}) {
					t.Errorf("registry %s: container from %s does not match %s", registry, local, name)
				}
			}
		}
	}
}

// The same name in another registry is another image.
func TestImageDiffersInAnotherRegistry(t *testing.T) {
	created := createdContainerFrom("org/app:1", "org/app:1", "docker.io/org/app:1")
	ms := models.NewMicroservice("ms-image", "org/app:1")
	if isImageEqual(created, ms, &models.Registry{URL: "quay.io"}) {
		t.Fatal("the change of the registry is not noticed")
	}
}

func TestFindLocalImage(t *testing.T) {
	const digest = "@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const otherDigest = "@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	c := jsonClient(t, []image.Summary{
		{RepoTags: []string{"org/app:1"}},
		{RepoDigests: []string{"registry.local:5000/app" + digest}},
	})
	for name, want := range map[string]bool{
		"org/app:1":                             true,
		"org/app":                               false,
		"org/app:2":                             false,
		"registry.local:5000/app" + digest:      true,
		"registry.local:5000/app" + otherDigest: false,
		"org/app" + digest:                      false,
	} {
		if got, err := c.FindLocalImage(name); err != nil || got != want {
			t.Errorf("FindLocalImage(%s) = %v, %v, want %v", name, got, err, want)
		}
	}
}
