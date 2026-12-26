package fieldagent

import (
	"sync"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/store"
)

func openFieldAgentTestDB(t *testing.T) {
	t.Helper()
	db := store.GetInstance()
	_ = db.Close()
	if err := db.Open(t.TempDir()); err != nil {
		t.Fatalf("open sqlite DB: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
}

func minimalControlPlaneForReconcileTest(uuid string) *models.ControlPlaneDeployment {
	return &models.ControlPlaneDeployment{
		ControllerUUID:     uuid,
		Namespace:          "default",
		Name:               "pot",
		ManifestYAML:       minimalReconcileManifestYAML(),
		DesiredState:       "running",
		Generation:         1,
		ObservedGeneration: 1,
		RuntimeState:       "running",
		Image:              "ghcr.io/datasance/controller:3.8.0-beta.0",

		ControllerRegistered: true,
	}
}

func minimalReconcileManifestYAML() string {
	return `apiVersion: edgelet.iofog.org/v1
kind: ControlPlane
metadata:
  name: pot
  namespace: default
spec:
  controller:
    image: ghcr.io/datasance/controller:3.8.0-beta.0
  auth:
    mode: embedded
    bootstrap:
      username: admin
      password: AdminPass123!
`
}

func TestReconcileControllerMicroservice_SkipsInitialRebuildAfterRegister(t *testing.T) {
	openFieldAgentTestDB(t)

	const uuid = "cp-reconcile-skip"
	cp := minimalControlPlaneForReconcileTest(uuid)
	if err := store.GetInstance().UpsertSystemControlPlane(cp); err != nil {
		t.Fatalf("upsert control plane: %v", err)
	}

	fa := &FieldAgent{}

	msList := []*models.Microservice{{
		MicroserviceUUID: uuid,
		IsController:     true,
		Rebuild:          true,
		ImageName:        cp.Image,
	}}
	fa.reconcileControllerMicroservice(msList, 0)

	got, found, err := store.GetInstance().GetSystemControlPlane()
	if err != nil || !found {
		t.Fatalf("get control plane: found=%v err=%v", found, err)
	}
	if got.Generation != 1 {
		t.Fatalf("expected generation unchanged at 1, got %d", got.Generation)
	}

	got, found, err = store.GetInstance().GetSystemControlPlane()
	if err != nil || !found {
		t.Fatalf("get control plane after skip: found=%v err=%v", found, err)
	}
	if !got.InitialRebuildSkipped {
		t.Fatal("expected initial_rebuild_skipped persisted in sqlite")
	}
	if msList[0].Rebuild {
		t.Fatal("expected rebuild flag cleared on microservice")
	}
}

func TestReconcileControllerMicroservice_HonorsLaterRebuild(t *testing.T) {
	openFieldAgentTestDB(t)

	const uuid = "cp-reconcile-pull"
	cp := minimalControlPlaneForReconcileTest(uuid)
	cp.InitialRebuildSkipped = true
	if err := store.GetInstance().UpsertSystemControlPlane(cp); err != nil {
		t.Fatalf("upsert control plane: %v", err)
	}

	fa := &FieldAgent{}
	msList := []*models.Microservice{{
		MicroserviceUUID: uuid,
		IsController:     true,
		Rebuild:          true,
		ImageName:        cp.Image,
	}}
	fa.reconcileControllerMicroservice(msList, 0)

	got, found, err := store.GetInstance().GetSystemControlPlane()
	if err != nil || !found {
		t.Fatalf("get control plane: found=%v err=%v", found, err)
	}
	if got.Generation != 2 {
		t.Fatalf("expected generation 2, got %d", got.Generation)
	}
}

func TestReconcileControllerMicroservice_IgnoresLocalImageName(t *testing.T) {
	for name, runImage := range map[string]string{
		"docker hub name":                    "docker.io/emirhandurmus/controller:3.8.0-beta.1",
		"cached image from another registry": "registry.local:5000/emirhandurmus/controller:3.8.0-beta.1",
	} {
		t.Run(name, func(t *testing.T) { testLocalImageNameIsIgnored(t, runImage) })
	}
}

func testLocalImageNameIsIgnored(t *testing.T, runImage string) {
	t.Helper()
	openFieldAgentTestDB(t)
	if err := store.GetInstance().EnsureDefaultLocalRegistries(); err != nil {
		t.Fatalf("seed registries: %v", err)
	}

	const uuid = "cp-reconcile-image-alias"
	cp := &models.ControlPlaneDeployment{
		ControllerUUID: uuid,
		Namespace:      "default",
		Name:           "pot",
		ManifestYAML: `apiVersion: edgelet.iofog.org/v1
kind: ControlPlane
metadata:
  name: pot
  namespace: default
spec:
  controller:
    image: emirhandurmus/controller:3.8.0-beta.1
    registry: 1
  auth:
    mode: embedded
    bootstrap:
      username: admin
      password: AdminPass123!
`,
		DesiredState:       "running",
		Generation:         1,
		ObservedGeneration: 1,
		RuntimeState:       "running",
		Image:              runImage,

		ControllerRegistered: true,
	}
	if err := store.GetInstance().UpsertSystemControlPlane(cp); err != nil {
		t.Fatalf("upsert control plane: %v", err)
	}

	fa := &FieldAgent{}
	msList := []*models.Microservice{{
		MicroserviceUUID: uuid,
		IsController:     true,
		ImageName:        "emirhandurmus/controller:3.8.0-beta.1",
		RegistryID:       1,
	}}
	fa.reconcileControllerMicroservice(msList, 0)

	got, found, err := store.GetInstance().GetSystemControlPlane()
	if err != nil || !found {
		t.Fatalf("get control plane: found=%v err=%v", found, err)
	}
	if got.Generation != 1 {
		t.Fatalf("expected generation unchanged at 1, got %d", got.Generation)
	}
}

func TestReconcileControllerMicroservice_BumpsGenerationOnImageChange(t *testing.T) {
	openFieldAgentTestDB(t)
	if err := store.GetInstance().EnsureDefaultLocalRegistries(); err != nil {
		t.Fatalf("seed registries: %v", err)
	}

	const uuid = "cp-reconcile-image-change"
	cp := &models.ControlPlaneDeployment{
		ControllerUUID: uuid,
		Namespace:      "default",
		Name:           "pot",
		ManifestYAML: `apiVersion: edgelet.iofog.org/v1
kind: ControlPlane
metadata:
  name: pot
  namespace: default
spec:
  controller:
    image: emirhandurmus/controller:3.8.0-beta.1
    registry: 1
  auth:
    mode: embedded
    bootstrap:
      username: admin
      password: AdminPass123!
`,
		DesiredState:       "running",
		Generation:         1,
		ObservedGeneration: 1,
		RuntimeState:       "running",
		Image:              "docker.io/emirhandurmus/controller:3.8.0-beta.1",

		ControllerRegistered: true,
	}
	if err := store.GetInstance().UpsertSystemControlPlane(cp); err != nil {
		t.Fatalf("upsert control plane: %v", err)
	}

	fa := &FieldAgent{}
	msList := []*models.Microservice{{
		MicroserviceUUID: uuid,
		IsController:     true,
		ImageName:        "emirhandurmus/controller:3.8.0-beta.2",
		RegistryID:       1,
	}}
	fa.reconcileControllerMicroservice(msList, 0)

	got, found, err := store.GetInstance().GetSystemControlPlane()
	if err != nil || !found {
		t.Fatalf("get control plane: found=%v err=%v", found, err)
	}
	if got.Generation != 2 {
		t.Fatalf("expected generation 2, got %d", got.Generation)
	}
	if got.Image != "emirhandurmus/controller:3.8.0-beta.2" {
		t.Fatalf("expected merged pot image ref, got %q", got.Image)
	}
}

func TestReconcileControllerMicroservice_BumpsGenerationOnRegistryDrift(t *testing.T) {
	openFieldAgentTestDB(t)
	if err := store.GetInstance().EnsureDefaultLocalRegistries(); err != nil {
		t.Fatalf("seed registries: %v", err)
	}

	const uuid = "cp-reconcile-registry-drift"
	cp := &models.ControlPlaneDeployment{
		ControllerUUID: uuid,
		Namespace:      "default",
		Name:           "pot",
		ManifestYAML: `apiVersion: edgelet.iofog.org/v1
kind: ControlPlane
metadata:
  name: pot
  namespace: default
spec:
  controller:
    image: emirhandurmus/controller:3.8.0-beta.1
    registry: 2
  auth:
    mode: embedded
    bootstrap:
      username: admin
      password: AdminPass123!
`,
		DesiredState:       "running",
		Generation:         1,
		ObservedGeneration: 1,
		RuntimeState:       "running",
		Image:              "emirhandurmus/controller:3.8.0-beta.1",

		ControllerRegistered: true,
	}
	if err := store.GetInstance().UpsertSystemControlPlane(cp); err != nil {
		t.Fatalf("upsert control plane: %v", err)
	}

	fa := &FieldAgent{}
	msList := []*models.Microservice{{
		MicroserviceUUID: uuid,
		IsController:     true,
		ImageName:        "emirhandurmus/controller:3.8.0-beta.1",
		RegistryID:       1,
	}}
	fa.reconcileControllerMicroservice(msList, 0)

	got, found, err := store.GetInstance().GetSystemControlPlane()
	if err != nil || !found {
		t.Fatalf("get control plane: found=%v err=%v", found, err)
	}
	if got.Generation != 2 {
		t.Fatalf("expected generation 2, got %d", got.Generation)
	}
}

func TestControllerRegistryDrift(t *testing.T) {
	regTwo := 2
	doc := &models.ControlPlaneManifest{
		Spec: models.ControlPlaneManifestSpec{
			Controller: struct {
				Image      string `yaml:"image" json:"image"`
				Registry   *int   `yaml:"registry,omitempty" json:"registry,omitempty"`
				Port       *int   `yaml:"port,omitempty" json:"port,omitempty"`
				PublicURL  string `yaml:"publicUrl,omitempty" json:"publicUrl,omitempty"`
				TrustProxy *bool  `yaml:"trustProxy,omitempty" json:"trustProxy,omitempty"`
			}{
				Registry: &regTwo,
			},
		},
	}
	if !controllerRegistryDrift(1, doc) {
		t.Fatal("expected registry drift when pot registry differs from manifest")
	}
	if controllerRegistryDrift(2, doc) {
		t.Fatal("expected no registry drift when registries match")
	}
	if !controllerRegistryDrift(1, &models.ControlPlaneManifest{}) {
		t.Fatal("expected registry drift when manifest registry is unset")
	}
	if controllerRegistryDrift(2, &models.ControlPlaneManifest{}) {
		t.Fatal("expected no registry drift for the registry that an unset one stands for")
	}
}

// The Controller sends a rebuild request once. A restart must not repeat it.
func TestReconcileControllerMicroservice_RestartDoesNotRepeatRebuild(t *testing.T) {
	for _, tt := range []struct {
		name           string
		initialSkipped bool
		wantGeneration int64
	}{
		{"initial rebuild is skipped", false, 1},
		{"later rebuild is done once", true, 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			openFieldAgentTestDB(t)
			const uuid = "cp-reconcile-restart"
			db := store.GetInstance()
			cp := minimalControlPlaneForReconcileTest(uuid)
			cp.InitialRebuildSkipped = tt.initialSkipped
			if err := db.UpsertSystemControlPlane(cp); err != nil {
				t.Fatal(err)
			}
			ms := models.NewMicroservice(uuid, cp.Image)
			ms.IsController = true
			ms.Rebuild = true
			if err := db.SaveControllerMicroservices([]*models.Microservice{ms}); err != nil {
				t.Fatal(err)
			}
			for range 3 { // the request, then two restarts that load the stored list
				stored, err := db.LoadControllerMicroservices()
				if err != nil {
					t.Fatal(err)
				}
				fa := &FieldAgent{}
				fa.reconcileControllerMicroservice(stored, storedMicroserviceList)
			}

			got, found, err := db.GetSystemControlPlane()
			if err != nil || !found {
				t.Fatalf("get control plane: found=%v err=%v", found, err)
			}
			if int64(got.Generation) != tt.wantGeneration {
				t.Fatalf("generation %d, want %d", got.Generation, tt.wantGeneration)
			}
		})
	}
}

// Other changes and status updates of the control plane run at the same time. None of the
// rebuild requests may get lost.
func TestReconcileControllerMicroservice_ParallelWriters(t *testing.T) {
	openFieldAgentTestDB(t)
	const uuid, requests = "cp-reconcile-parallel", 50
	db := store.GetInstance()
	cp := minimalControlPlaneForReconcileTest(uuid)
	cp.InitialRebuildSkipped = true
	if err := db.UpsertSystemControlPlane(cp); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	wg.Go(func() {
		for done := 0; done < requests; {
			before, _, err := db.GetSystemControlPlane()
			if err != nil {
				t.Error(err)
				return
			}
			changed, err := db.ChangeSystemControlPlaneManifest(before, before.ManifestYAML, before.Image)
			if err != nil {
				t.Error(err)
				return
			}
			if changed {
				done++
			}
			if _, err := db.UpdateSystemControlPlaneStatus(before); err != nil {
				t.Error(err)
				return
			}
		}
	})
	fa := &FieldAgent{}
	for range requests {
		ms := &models.Microservice{MicroserviceUUID: uuid, IsController: true, Rebuild: true, ImageName: cp.Image}
		for ms.Rebuild {
			fa.reconcileControllerMicroservice([]*models.Microservice{ms}, 0)
		}
	}
	wg.Wait()

	got, found, err := db.GetSystemControlPlane()
	if err != nil || !found {
		t.Fatalf("get control plane: found=%v err=%v", found, err)
	}
	if want := int64(1 + 2*requests); got.Generation != want {
		t.Fatalf("generation %d, want %d", got.Generation, want)
	}
}
