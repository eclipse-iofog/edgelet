package oci

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/modelpull"
	"github.com/eclipse-iofog/edgelet/internal/modelpull/format"
	"github.com/eclipse-iofog/edgelet/internal/modelpull/ocistore"
	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/utils/fsutil"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

type registryFixture struct {
	tag          string
	manifest     []byte
	manifestDesc ocispec.Descriptor
	blobs        map[string][]byte
	failAfter    map[string]int
	blobGets     map[string]int
	mu           sync.Mutex
}

func dockerModelFixture(t *testing.T, layer []byte) *registryFixture {
	t.Helper()
	config := []byte(`{"config":{"format":"gguf","size":"32"},"files":[]}`)
	configDigest := digest.FromBytes(config)
	layerDigest := digest.FromBytes(layer)
	manifest := ocispec.Manifest{
		MediaType: ocispec.MediaTypeImageManifest,
		Config: ocispec.Descriptor{
			MediaType: format.MediaDockerModelConfigV01,
			Digest:    configDigest,
			Size:      int64(len(config)),
		},
		Layers: []ocispec.Descriptor{{
			MediaType: format.MediaDockerGGUF,
			Digest:    layerDigest,
			Size:      int64(len(layer)),
		}},
	}
	manifest.SchemaVersion = 2
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	manifestDigest := digest.FromBytes(raw)
	return &registryFixture{
		tag:      "4b-q8_0",
		manifest: raw,
		manifestDesc: ocispec.Descriptor{
			MediaType: ocispec.MediaTypeImageManifest,
			Digest:    manifestDigest,
			Size:      int64(len(raw)),
		},
		blobs: map[string][]byte{
			string(configDigest): config,
			string(layerDigest):  layer,
		},
		failAfter: map[string]int{},
	}
}

func (f *registryFixture) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/" || r.URL.Path == "/v2" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if strings.Contains(r.URL.Path, "/manifests/") {
			f.serveManifest(w, r)
			return
		}
		if strings.Contains(r.URL.Path, "/blobs/") {
			f.serveBlob(w, r)
			return
		}
		http.NotFound(w, r)
	})
}

func (f *registryFixture) serveManifest(w http.ResponseWriter, r *http.Request) {
	ref := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	if ref != f.tag && ref != string(f.manifestDesc.Digest) && ref != "latest" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ocispec.MediaTypeImageManifest)
	w.Header().Set("Docker-Content-Digest", string(f.manifestDesc.Digest))
	w.Header().Set("Content-Length", strconv.Itoa(len(f.manifest)))
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = w.Write(f.manifest)
}

func (f *registryFixture) serveBlob(w http.ResponseWriter, r *http.Request) {
	digestRef := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	f.mu.Lock()
	payload, ok := f.blobs[digestRef]
	failAfter := f.failAfter[digestRef]
	if r.Method == http.MethodGet {
		if f.blobGets == nil {
			f.blobGets = map[string]int{}
		}
		f.blobGets[digestRef]++
	}
	f.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}

	start := int64(0)
	if rng := r.Header.Get("Range"); strings.HasPrefix(rng, "bytes=") {
		spec := strings.TrimPrefix(rng, "bytes=")
		spec = strings.TrimSuffix(spec, "-")
		if n, err := strconv.ParseInt(spec, 10, 64); err == nil {
			start = n
		}
	}

	if start > 0 {
		if start > int64(len(payload)) {
			http.Error(w, "invalid range", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		body := payload[start:]
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Range", "bytes "+strconv.FormatInt(start, 10)+"-"+strconv.Itoa(len(payload)-1)+"/"+strconv.Itoa(len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusPartialContent)
		if r.Method != http.MethodHead {
			_, _ = w.Write(body)
		}
		return
	}

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Docker-Content-Digest", digestRef)
	if r.Method != http.MethodHead && failAfter > 0 && failAfter < len(payload) {
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload[:failAfter])
		f.mu.Lock()
		delete(f.failAfter, digestRef)
		f.mu.Unlock()
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = w.Write(payload)
}

func startFixtureRegistry(t *testing.T, fixture *registryFixture) (*httptest.Server, *models.Registry) {
	t.Helper()
	srv := httptest.NewServer(fixture.handler())
	t.Cleanup(srv.Close)
	reg := models.NewRegistryBuilder().
		SetID(1).
		SetURL(srv.URL).
		SetType(models.RegistryTypeOCI).
		SetIsPublic(true).
		SetInsecure(true).
		Build()
	return srv, reg
}

func TestAdapterPull_DockerModelSpec(t *testing.T) {
	layer := []byte("GGUF-fake-weights-for-edgelet")
	fixture := dockerModelFixture(t, layer)
	_, reg := startFixtureRegistry(t, fixture)

	root := t.TempDir()
	adapter := &Adapter{}
	result, err := adapter.Pull(context.Background(), modelpull.Request{
		Name:       "gemma3",
		Repo:       "ai/gemma3",
		Revision:   "4b-q8_0",
		Registry:   reg,
		ModelsRoot: root,
		FormatHint: models.ModelFormatGGUF,
	})
	if err != nil {
		t.Fatalf("pull: %v", err)
	}
	if result.Digest != string(fixture.manifestDesc.Digest) {
		t.Fatalf("digest: got %q want %q", result.Digest, fixture.manifestDesc.Digest)
	}
	if result.RevisionKind != modelpull.RevisionKindTag || !result.RevisionFloating {
		t.Fatalf("revision: %+v", result)
	}
	if result.Format != models.ModelFormatGGUF {
		t.Fatalf("format: got %q", result.Format)
	}

	contentFile := filepath.Join(root, "gemma3", "content", "model.gguf")
	got, err := os.ReadFile(contentFile)
	if err != nil {
		t.Fatalf("read content: %v", err)
	}
	if !bytes.Equal(got, layer) {
		t.Fatal("materialized weights mismatch")
	}

	store, err := ocistore.Open(filepath.Join(root, "oci-store"))
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	layout, err := store.ReadLayout()
	if err != nil || layout.Version != "1.0.0" {
		t.Fatalf("layout: %+v err=%v", layout, err)
	}
	idx, err := store.ReadIndex()
	if err != nil {
		t.Fatalf("index: %v", err)
	}
	if len(idx.Models) != 1 || idx.Models[0].ID != result.Digest {
		t.Fatalf("index entry: %+v", idx.Models)
	}
	if len(idx.Models[0].Tags) != 1 || idx.Models[0].Tags[0] != "ai/gemma3:4b-q8_0" {
		t.Fatalf("index tags: %v", idx.Models[0].Tags)
	}

	onDiskRaw, err := os.ReadFile(filepath.Join(root, "gemma3", "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	var onDisk modelpull.OnDiskManifest
	if err := json.Unmarshal(onDiskRaw, &onDisk); err != nil {
		t.Fatalf("decode manifest.json: %v", err)
	}
	if onDisk.Digest != result.Digest || onDisk.RegistryType != models.RegistryTypeOCI {
		t.Fatalf("on-disk manifest: %+v", onDisk)
	}
	if len(onDisk.ContentPaths) == 0 || onDisk.OCIModelConfig == nil {
		t.Fatalf("expected content paths and oci model config, got %+v", onDisk)
	}
}

func TestAdapterPull_ResumeInterruptedBlob(t *testing.T) {
	layer := bytes.Repeat([]byte("W"), 32*1024)
	fixture := dockerModelFixture(t, layer)
	layerDigest := string(digest.FromBytes(layer))
	fixture.failAfter[layerDigest] = 4096
	_, reg := startFixtureRegistry(t, fixture)

	root := t.TempDir()
	req := modelpull.Request{
		Name:       "gemma3",
		Repo:       "ai/gemma3",
		Revision:   "4b-q8_0",
		Registry:   reg,
		ModelsRoot: root,
	}
	adapter := &Adapter{}
	_, err := adapter.Pull(context.Background(), req)
	if err == nil {
		t.Fatal("expected first pull to fail on interrupted blob")
	}

	store, err := ocistore.Open(filepath.Join(root, "oci-store"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	n, err := store.IncompleteSize(layerDigest)
	if err != nil {
		t.Fatalf("incomplete size: %v", err)
	}
	if n == 0 {
		t.Fatal("expected incomplete blob to be retained")
	}
	if _, err := os.Stat(filepath.Join(root, "gemma3", "manifest.json")); !os.IsNotExist(err) {
		t.Fatal("manifest.json must not be written for a failed pull")
	}

	result, err := adapter.Pull(context.Background(), req)
	if err != nil {
		t.Fatalf("resume pull: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(root, "gemma3", "content", "model.gguf"))
	if err != nil {
		t.Fatalf("read resumed content: %v", err)
	}
	if !bytes.Equal(got, layer) {
		t.Fatalf("resumed content mismatch (len=%d)", len(got))
	}
	has, err := store.HasBlob(layerDigest)
	if err != nil || !has {
		t.Fatalf("expected complete blob after resume, has=%v err=%v", has, err)
	}
	if result.Digest != string(fixture.manifestDesc.Digest) {
		t.Fatalf("digest after resume: %q", result.Digest)
	}
}

func orasArtifactFixture(t *testing.T, layer []byte, filename string) *registryFixture {
	t.Helper()
	config := []byte(`{}`)
	configDigest := digest.FromBytes(config)
	layerDigest := digest.FromBytes(layer)
	manifest := ocispec.Manifest{
		MediaType: ocispec.MediaTypeImageManifest,
		Config: ocispec.Descriptor{
			MediaType: ocispec.MediaTypeEmptyJSON,
			Digest:    configDigest,
			Size:      int64(len(config)),
		},
		Layers: []ocispec.Descriptor{{
			MediaType: "application/octet-stream",
			Digest:    layerDigest,
			Size:      int64(len(layer)),
			Annotations: map[string]string{
				format.AnnotationTitle: filename,
			},
		}},
	}
	manifest.SchemaVersion = 2
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	manifestDigest := digest.FromBytes(raw)
	return &registryFixture{
		tag:      "latest",
		manifest: raw,
		manifestDesc: ocispec.Descriptor{
			MediaType: ocispec.MediaTypeImageManifest,
			Digest:    manifestDigest,
			Size:      int64(len(raw)),
		},
		blobs: map[string][]byte{
			string(configDigest): config,
			string(layerDigest):  layer,
		},
		failAfter: map[string]int{},
	}
}

func TestAdapterPull_KnowledgeORASLeavesModelsStoreUntouched(t *testing.T) {
	layer := []byte("knowledge-corpus")
	fixture := orasArtifactFixture(t, layer, "corpus.jsonl")
	_, reg := startFixtureRegistry(t, fixture)

	disk := t.TempDir()
	knowledgeRoot := modelpull.KnowledgeRoot(disk)
	modelsRoot := modelpull.Root(disk)
	if err := os.MkdirAll(modelsRoot, 0o755); err != nil {
		t.Fatalf("mkdir models: %v", err)
	}

	result, err := (&Adapter{GenericORAS: true}).Pull(context.Background(), modelpull.Request{
		Name:       "product-docs",
		Repo:       "acme/docs",
		Revision:   "",
		Registry:   reg,
		ModelsRoot: knowledgeRoot,
		FormatHint: models.KnowledgeFormatJSONL,
	})
	if err != nil {
		t.Fatalf("knowledge pull: %v", err)
	}
	if !result.RevisionFloating || result.ResolvedRevision != "latest" {
		t.Fatalf("empty revision should resolve to latest and float, got %+v", result)
	}
	got, err := os.ReadFile(filepath.Join(knowledgeRoot, "product-docs", "content", "corpus.jsonl"))
	if err != nil {
		t.Fatalf("read content: %v", err)
	}
	if !bytes.Equal(got, layer) {
		t.Fatal("materialized knowledge content mismatch")
	}
	if _, err := os.Stat(filepath.Join(knowledgeRoot, "oci-store", "layout.json")); err != nil {
		t.Fatalf("knowledge oci-store missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(modelsRoot, "oci-store")); !os.IsNotExist(err) {
		t.Fatal("knowledge pull must not create models/oci-store")
	}
	if result.OCIModelConfig != nil {
		t.Fatal("knowledge pull must not record a model-spec config")
	}
}

func TestAdapterPull_ModelSpecKnowledgeUsesORAS(t *testing.T) {
	layer := []byte("GGUF-as-knowledge")
	fixture := dockerModelFixture(t, layer)
	_, reg := startFixtureRegistry(t, fixture)
	root := t.TempDir()
	result, err := (&Adapter{GenericORAS: true}).Pull(context.Background(), modelpull.Request{
		Name:       "docs-from-model-spec",
		Repo:       "ai/gemma3",
		Revision:   "4b-q8_0",
		Registry:   reg,
		ModelsRoot: root,
	})
	if err != nil {
		t.Fatalf("oras fallback pull: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "docs-from-model-spec", "content", "model.gguf")); !os.IsNotExist(err) {
		t.Fatal("knowledge pull must not use the docker model-spec unpacker (model.gguf)")
	}
	got, err := os.ReadFile(filepath.Join(root, "docs-from-model-spec", "content", "model.bin"))
	if err != nil {
		t.Fatalf("expected ORAS single-layer name model.bin: %v", err)
	}
	if !bytes.Equal(got, layer) {
		t.Fatal("ORAS-materialized content mismatch")
	}
	if result.OCIModelConfig != nil {
		t.Fatal("knowledge ORAS pull must not attach docker model config")
	}
}

func TestAdapterPull_RejectsNonOCIRegistry(t *testing.T) {
	adapter := &Adapter{}
	hf := models.NewRegistryBuilder().SetID(5).SetURL("https://huggingface.co").SetType(models.RegistryTypeHF).Build()
	_, err := adapter.Pull(context.Background(), modelpull.Request{
		Name:       "x",
		Repo:       "org/repo",
		Registry:   hf,
		ModelsRoot: t.TempDir(),
	})
	if err == nil || !strings.Contains(err.Error(), "cannot pull OCI") {
		t.Fatalf("expected hf registry rejection, got %v", err)
	}
}

func TestAdapterPull_IgnoresSpecFiles(t *testing.T) {
	layer := []byte("full-artifact")
	fixture := dockerModelFixture(t, layer)
	_, reg := startFixtureRegistry(t, fixture)
	root := t.TempDir()
	_, err := (&Adapter{}).Pull(context.Background(), modelpull.Request{
		Name:       "gemma3",
		Repo:       "ai/gemma3",
		Revision:   "",
		Registry:   reg,
		ModelsRoot: root,
	})
	if err != nil {
		t.Fatalf("pull: %v", err)
	}
	// empty revision → latest; fixture serves "latest" as the same manifest
	if _, err := os.Stat(filepath.Join(root, "gemma3", "content", "model.gguf")); err != nil {
		t.Fatalf("expected full artifact in content/: %v", err)
	}
}

func pullFixture(t *testing.T, reg *models.Registry, root, name string, disk modelpull.DiskGuard) {
	t.Helper()
	if _, err := (&Adapter{}).Pull(context.Background(), modelpull.Request{
		Name: name, Repo: "ai/m", Revision: "4b-q8_0", Registry: reg, ModelsRoot: root, Disk: disk,
	}); err != nil {
		t.Fatalf("pull %s: %v", name, err)
	}
}

func readModel(t *testing.T, root, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(modelpull.ContentDir(root, name), "model.gguf"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

type recordingDisk struct{ needed []int64 }

func (d *recordingDisk) Ensure(needed int64) error {
	d.needed = append(d.needed, needed)
	return nil
}

// A microservice with a writable mount changes one model. The other model and the next
// pull must not see that change.
func TestAdapterPull_WrittenModelDoesNotReachOthers(t *testing.T) {
	const weights = "original-weights"
	fixture := dockerModelFixture(t, []byte(weights))
	_, reg := startFixtureRegistry(t, fixture)
	root := t.TempDir()
	disk := &recordingDisk{}
	layer := string(digest.FromString(weights))

	pullFixture(t, reg, root, "one", disk)
	pullFixture(t, reg, root, "two", disk)
	if n := fixture.blobGets[layer]; n != 1 {
		t.Fatalf("the layer was downloaded %d times", n)
	}
	if len(disk.needed) != 2 || disk.needed[1] != int64(len(weights)) {
		t.Fatalf("the second model needs a copy of the layer: %v", disk.needed)
	}

	f, err := os.OpenFile(filepath.Join(modelpull.ContentDir(root, "one"), "model.gguf"), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("CHANGED"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if got := readModel(t, root, "two"); got != weights {
		t.Fatalf("the other model changed: %q", got)
	}
	pullFixture(t, reg, root, "three", disk)
	if n := fixture.blobGets[layer]; n != 2 {
		t.Fatalf("the changed layer was downloaded %d times, want 2", n)
	}
	if got := readModel(t, root, "three"); got != weights {
		t.Fatalf("a changed blob was used again: %q", got)
	}
}

func TestAdapterPull_SameBlobAtTheSameTime(t *testing.T) {
	fixture := dockerModelFixture(t, bytes.Repeat([]byte("w"), 1<<20))
	_, reg := startFixtureRegistry(t, fixture)
	root := t.TempDir()
	var wg sync.WaitGroup
	for _, name := range []string{"a", "b", "c"} {
		row := *reg
		wg.Go(func() {
			if _, err := (&Adapter{}).Pull(context.Background(), modelpull.Request{
				Name: name, Repo: "ai/m", Revision: "4b-q8_0", Registry: &row, ModelsRoot: root,
			}); err != nil {
				t.Errorf("pull %s: %v", name, err)
			}
		})
	}
	wg.Wait()
	for blob, n := range fixture.blobGets {
		if n != 1 {
			t.Errorf("blob %s was downloaded %d times", blob, n)
		}
	}
}

func layerFixture(t *testing.T, layers ...ocispec.Descriptor) *registryFixture {
	t.Helper()
	fixture := dockerModelFixture(t, []byte("unused"))
	var manifest ocispec.Manifest
	if err := json.Unmarshal(fixture.manifest, &manifest); err != nil {
		t.Fatal(err)
	}
	manifest.Layers = nil
	for _, layer := range layers {
		layer.Digest = digest.FromBytes(layer.Data)
		layer.Size = int64(len(layer.Data))
		fixture.blobs[string(layer.Digest)] = layer.Data
		layer.Data = nil
		manifest.Layers = append(manifest.Layers, layer)
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	fixture.manifest = raw
	fixture.manifestDesc.Digest = digest.FromBytes(raw)
	fixture.manifestDesc.Size = int64(len(raw))
	return fixture
}

func tarOf(t *testing.T, name, content string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: name, Size: int64(len(content)), Mode: 0o644}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// Layers can name the same path. Writing the second one must not damage a stored blob.
func TestAdapterPull_LayersWithTheSamePath(t *testing.T) {
	license := func(text string) ocispec.Descriptor {
		return ocispec.Descriptor{MediaType: format.MediaDockerLicense, Data: []byte(text)}
	}
	for name, tc := range map[string]struct {
		layers []ocispec.Descriptor
		want   string
	}{
		"same layer twice": {[]ocispec.Descriptor{license("text"), license("text")}, "text"},
		"two layers":       {[]ocispec.Descriptor{license("first"), license("second")}, "second"},
		"tar over a layer": {[]ocispec.Descriptor{license("first"), {MediaType: ocispec.MediaTypeImageLayer, Data: tarOf(t, "LICENSE", "from tar")}}, "from tar"},
	} {
		t.Run(name, func(t *testing.T) {
			fixture := layerFixture(t, tc.layers...)
			_, reg := startFixtureRegistry(t, fixture)
			root := t.TempDir()
			pullFixture(t, reg, root, "m", nil)
			got, err := os.ReadFile(filepath.Join(modelpull.ContentDir(root, "m"), "LICENSE"))
			if err != nil || string(got) != tc.want {
				t.Fatalf("got %q, %v, want %q", got, err, tc.want)
			}
			store, err := ocistore.Open(modelpull.OCIStoreDir(root))
			if err != nil {
				t.Fatal(err)
			}
			for _, layer := range tc.layers {
				raw, err := store.ReadBlob(string(digest.FromBytes(layer.Data)))
				if err != nil || !bytes.Equal(raw, layer.Data) {
					t.Fatalf("stored blob was damaged: %q, %v", raw, err)
				}
			}
		})
	}
}

func TestAdapterPull_NewVersionSharesTheUnchangedLayer(t *testing.T) {
	weights := ocispec.Descriptor{MediaType: format.MediaDockerGGUF, Data: []byte("weights")}
	license := func(text string) ocispec.Descriptor {
		return ocispec.Descriptor{MediaType: format.MediaDockerLicense, Data: []byte(text)}
	}
	root := t.TempDir()
	disk := &recordingDisk{}
	for _, text := range []string{"v1", "v2 text"} {
		_, reg := startFixtureRegistry(t, layerFixture(t, weights, license(text)))
		pullFixture(t, reg, root, "m", disk)
		blob, err := os.Stat(filepath.Join(modelpull.OCIStoreDir(root), "blobs", "sha256", digest.FromBytes(weights.Data).Encoded()))
		if err != nil {
			t.Fatal(err)
		}
		content, err := os.Stat(filepath.Join(modelpull.ContentDir(root, "m"), "model.gguf"))
		if err != nil {
			t.Fatal(err)
		}
		if _, links, ok := fsutil.Links(blob); ok && links == 1 {
			t.Skip("the file system clones files")
		}
		if !os.SameFile(blob, content) {
			t.Fatalf("%s: the model must share the file of the blob", text)
		}
	}
	if got := disk.needed[1]; got != int64(len("v2 text")) {
		t.Fatalf("the new version needs only its new layer, the check asked for %d bytes", got)
	}
}

func TestAdapterPull_DiskCheckCountsUnpackedTar(t *testing.T) {
	data := tarOf(t, "docs.txt", "text")
	_, reg := startFixtureRegistry(t, layerFixture(t, ocispec.Descriptor{MediaType: ocispec.MediaTypeImageLayer, Data: data}))
	disk := &recordingDisk{}
	pullFixture(t, reg, t.TempDir(), "m", disk)
	if got := disk.needed[0]; got < int64(2*len(data)) {
		t.Fatalf("the check asked for %d bytes, want at least %d", got, 2*len(data))
	}
}

func TestAdapterPull_FinishesCompletePartialFile(t *testing.T) {
	layer := []byte("complete-weights")
	for name, partial := range map[string]string{"good": string(layer), "damaged": "complete-WEIGHTS"} {
		t.Run(name, func(t *testing.T) {
			fixture := dockerModelFixture(t, layer)
			_, reg := startFixtureRegistry(t, fixture)
			root := t.TempDir()
			dir := filepath.Join(modelpull.OCIStoreDir(root), "blobs", "sha256")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, digest.FromBytes(layer).Encoded()+".incomplete"), []byte(partial), 0o644); err != nil {
				t.Fatal(err)
			}
			pullFixture(t, reg, root, "m", nil)
			if got := readModel(t, root, "m"); got != string(layer) {
				t.Fatalf("got %q", got)
			}
			want := 0
			if name == "damaged" {
				want = 1
			}
			if n := fixture.blobGets[string(digest.FromBytes(layer))]; n != want {
				t.Fatalf("downloaded %d times, want %d", n, want)
			}
		})
	}
}
