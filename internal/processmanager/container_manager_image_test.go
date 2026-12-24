package processmanager

import (
	"context"
	"slices"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/statusreporter"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
)

// listedImageEngine lists a pulled image under one name only.
type listedImageEngine struct {
	recreateTestEngine
	listed  string
	created string
	source  string
}

func (e *listedImageEngine) FindLocalImage(ref, _ string, _ bool) (bool, error) {
	return ref == e.listed, nil
}

func (e *listedImageEngine) CreateContainer(ms *models.Microservice, hostName string) (string, error) {
	e.created = ms.ContainerImage()
	e.source = ms.ContainerSourceImage()
	return e.recreateTestEngine.CreateContainer(ms, hostName)
}

func TestUpdateContainerUsesNameThatEngineLists(t *testing.T) {
	for _, tt := range []struct{ image, registry, listed, source string }{
		{"alpine:3", "docker.io", "docker.io/library/alpine:3", "docker.io/library/alpine:3"},
		{"org/app:1", "index.docker.io", "org/app:1", "docker.io/org/app:1"},
		{"library/alpine:3", "index.docker.io", "alpine:3", "docker.io/library/alpine:3"},
		{"org/app:1", "registry.local:5000", "docker.io/org/app:1", "registry.local:5000/org/app:1"},
		{"org/app:1", "quay.io", "quay.io/org/app:1", "quay.io/org/app:1"},
	} {
		t.Run(tt.registry+" "+tt.image, func(t *testing.T) {
			openLocalReconcileTestDB(t)
			t.Cleanup(func() { statusreporter.GetInstance().ResetProcessManagerStatus() })
			eng := &listedImageEngine{listed: tt.listed}
			cm := NewContainerManager(eng, &lifecycleTestMSM{registry: &models.Registry{URL: tt.registry}}, "podman")
			cm.logger = logging.NewModuleLogger("test-container-manager")
			ms := models.NewMicroservice("ms-image", tt.image)
			ms.RegistryID = 1

			if err := cm.UpdateContainer(context.Background(), ms, false); err != nil {
				t.Fatalf("UpdateContainer: %v", err)
			}
			if eng.created != tt.listed || eng.source != tt.source {
				t.Fatalf("created from %q for %q, want %q for %q", eng.created, eng.source, tt.listed, tt.source)
			}
			if ms.ImageName != tt.image {
				t.Fatalf("the update changed the image name to %q", ms.ImageName)
			}
			if !eng.pullCalled || !slices.Contains(eng.ops, "create") {
				t.Fatalf("pull %v, operations %v", eng.pullCalled, eng.ops)
			}
		})
	}
}
