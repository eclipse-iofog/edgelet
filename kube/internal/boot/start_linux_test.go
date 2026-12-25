//go:build linux && cgo

package boot

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	containerd "github.com/containerd/containerd/v2/client"
	"github.com/containerd/containerd/v2/core/images"
	"github.com/containerd/containerd/v2/pkg/namespaces"
	"github.com/containerd/errdefs"
	"github.com/eclipse-iofog/edgelet-kube/internal/cgroup"
	kubecontainerd "github.com/eclipse-iofog/edgelet-kube/internal/containerd"
	kubeimages "github.com/eclipse-iofog/edgelet-kube/internal/images"
	"github.com/eclipse-iofog/edgelet-kube/scripts/airgap"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"golang.org/x/sys/unix"
)

func TestMain(m *testing.M) {
	handled, err := kubecontainerd.MaybeRunChild(os.Args)
	if handled {
		if err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "containerd child: %v\n", err)
			unix.Exit(1)
		}
		unix.Exit(0)
	}
	m.Run()
}

func TestEmptyDirectoryPinsListBeforeKubelet(t *testing.T) {
	dir := filepath.Join("/tmp", fmt.Sprintf("edgelet-kube-images-%d", os.Getpid()))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.RemoveAll(dir)
	})
	logFile, err := os.Create(filepath.Join(dir, "child.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = logFile.Close()
	}()

	imagesDir := filepath.Join(dir, "images")
	sock := filepath.Join(dir, "containerd.sock")
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)

	want := airgap.ImagesFor(runtime.GOARCH)
	var mu sync.Mutex
	var pulled []string
	proc, err := Start(ctx, Config{
		CgroupDriver: cgroup.Systemd,
		Socket:       sock,
		Root:         filepath.Join(dir, "root"),
		State:        filepath.Join(dir, "state"),
		CNIConfDir:   filepath.Join(dir, "net.d"),
		ImagesDir:    imagesDir,
		Settle:       200 * time.Millisecond,
		Log:          logFile,
		Pull: func(ctx context.Context, ref string) error {
			mu.Lock()
			pulled = append(pulled, ref)
			mu.Unlock()
			return seedImage(ctx, sock, ref)
		},
		Datastore: func(context.Context) error { return nil },
	})
	if err != nil {
		body, _ := os.ReadFile(logFile.Name())
		t.Fatalf("start: %v\n%s", err, body)
	}
	t.Cleanup(proc.Stop)
	if err := proc.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	waitPinned(t, sock, want[len(want)-1])
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(pulled, "\n") != strings.Join(want, "\n") {
		t.Fatalf("pulled %v", pulled)
	}
	assertPinned(t, sock, want)
	assertAbsentFromDefaultNamespace(t, sock, want[0])
	if kubeletRunning() {
		t.Fatal("kubelet is running")
	}
	pid := proc.Pid()
	cmdline := processCmdline(t, pid)
	if !strings.Contains(cmdline, kubecontainerd.ChildArg) {
		t.Fatalf("cmdline %q", cmdline)
	}

	repo := want[0][:strings.LastIndex(want[0][:strings.Index(want[0], "@")], ":")]
	assertNamed(t, sock, repo+want[0][strings.Index(want[0], "@"):])

	const added = "example.com/edgelet-kube-added:1"
	if err := os.WriteFile(filepath.Join(imagesDir, "added.tar"), dockerTar(t, added), 0o644); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for !imagePinned(t, sock, added) {
		if time.Now().After(deadline) {
			body, _ := os.ReadFile(logFile.Name())
			names := imageNames(t, sock)
			t.Fatalf("added image was not imported, have %v\n%s", names, body)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if proc.Pid() != pid {
		t.Fatalf("containerd pid %d, was %d", proc.Pid(), pid)
	}
	if processCmdline(t, pid) == "" {
		t.Fatal("containerd process exited")
	}
	if kubeletRunning() {
		t.Fatal("kubelet is running")
	}
}

// The archive holds the image for this platform only, as the packaged one does.
func TestArchiveWithOnePlatformIsImported(t *testing.T) {
	dir := filepath.Join("/tmp", fmt.Sprintf("edgelet-kube-platform-%d", os.Getpid()))
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	imagesDir := filepath.Join(dir, "images")
	if err := os.MkdirAll(imagesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const tagged = "example.com/platform/app:1"
	body, index := platformTar(t, tagged, "first")
	if err := os.WriteFile(filepath.Join(imagesDir, "app.tar"), body, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	sock := filepath.Join(dir, "containerd.sock")
	proc, err := Start(ctx, Config{
		CgroupDriver: cgroup.Systemd,
		Socket:       sock,
		Root:         filepath.Join(dir, "root"),
		State:        filepath.Join(dir, "state"),
		CNIConfDir:   filepath.Join(dir, "net.d"),
		ImagesDir:    imagesDir,
		Log:          io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(proc.Stop)
	if err := proc.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	assertPinned(t, sock, []string{tagged + "@" + index})
	assertNamed(t, sock, "example.com/platform/app@"+index)
	assertTarget(t, sock, tagged, index)

	// A newer archive with the same tag moves the tag.
	body, newer := platformTar(t, tagged, "second")
	if err := os.WriteFile(filepath.Join(imagesDir, "newer.tar"), body, 0o644); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(15 * time.Second); !imagePinned(t, sock, tagged+"@"+newer); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("newer image was not imported, have %v", imageNames(t, sock))
		}
	}
	for _, name := range []string{tagged, tagged + "@" + newer, "example.com/platform/app@" + newer} {
		assertTarget(t, sock, name, newer)
	}
	assertTarget(t, sock, tagged+"@"+index, index)
}

// The tag can point at another image before the pinned one is downloaded: an
// earlier list used it, or a pod pulled it by tag.
func TestDownloadReplacesOldImageUnderTag(t *testing.T) {
	const tag = "docker.io/portainer/pause:latest"
	const repo = "docker.io/portainer/pause"
	const registry = "registry.example"
	want := "sha256:" + strings.Repeat("a", 64)
	dir := filepath.Join("/tmp", fmt.Sprintf("edgelet-kube-retag-%d", os.Getpid()))
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	sock := filepath.Join(dir, "containerd.sock")
	proc, err := Start(ctx, Config{
		CgroupDriver: cgroup.Systemd,
		Socket:       sock,
		Root:         filepath.Join(dir, "root"),
		State:        filepath.Join(dir, "state"),
		CNIConfDir:   filepath.Join(dir, "net.d"),
		ImagesDir:    filepath.Join(dir, "images"),
		Images:       []string{tag + "@" + want},
		Registry:     registry,
		Log:          io.Discard,
		// The image service records the digest without the tag.
		Pull: func(ctx context.Context, _ string) error {
			return errors.Join(seedImage(ctx, sock, tag), seedImage(ctx, sock, repo+"@"+want))
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(proc.Stop)
	if err := proc.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	last := registry + "/" + tag
	waitPinned(t, sock, last)
	for _, name := range []string{tag, tag + "@" + want, repo + "@" + want, last, last + "@" + want, registry + "/" + repo + "@" + want} {
		assertTarget(t, sock, name, want)
	}
}

func TestArchiveWithoutLayerIsReported(t *testing.T) {
	dir := filepath.Join("/tmp", fmt.Sprintf("edgelet-kube-layer-%d", os.Getpid()))
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	imagesDir := filepath.Join(dir, "images")
	if err := os.MkdirAll(imagesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const tagged = "example.com/layer/app:1"
	body, _ := platformTar(t, tagged, "first", ocispec.Descriptor{MediaType: ocispec.MediaTypeImageLayer, Digest: digest.FromString("absent layer"), Size: 12})
	if err := os.WriteFile(filepath.Join(imagesDir, "app.tar"), body, 0o644); err != nil {
		t.Fatal(err)
	}
	logFile, err := os.Create(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logFile.Close() })
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	proc, err := Start(ctx, Config{
		CgroupDriver: cgroup.Systemd,
		Socket:       filepath.Join(dir, "containerd.sock"),
		Root:         filepath.Join(dir, "root"),
		State:        filepath.Join(dir, "state"),
		CNIConfDir:   filepath.Join(dir, "net.d"),
		ImagesDir:    imagesDir,
		Log:          logFile,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(proc.Stop)
	if err := proc.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(logFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "app.tar does not contain "+tagged) {
		t.Fatalf("log %s", out)
	}
}

// platformTar is an OCI archive whose image index also lists an absent platform.
// layers are listed in the manifest and left out of the archive.
func platformTar(t *testing.T, tagged, author string, layers ...ocispec.Descriptor) ([]byte, string) {
	t.Helper()
	blobs := map[string][]byte{}
	add := func(mediaType string, value any) ocispec.Descriptor {
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		d := digest.FromBytes(body)
		blobs["blobs/sha256/"+d.Encoded()] = body
		return ocispec.Descriptor{MediaType: mediaType, Digest: d, Size: int64(len(body))}
	}
	platform := ocispec.Platform{OS: "linux", Architecture: runtime.GOARCH}
	config := add(ocispec.MediaTypeImageConfig, ocispec.Image{Author: author, Platform: platform, RootFS: ocispec.RootFS{Type: "layers"}})
	here := add(ocispec.MediaTypeImageManifest, ocispec.Manifest{MediaType: ocispec.MediaTypeImageManifest, Config: config, Layers: append([]ocispec.Descriptor{}, layers...)})
	here.Platform = &platform
	absent := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromString("absent"), Size: 6, Platform: &ocispec.Platform{OS: "linux", Architecture: "s390x"}}
	index := add(ocispec.MediaTypeImageIndex, ocispec.Index{MediaType: ocispec.MediaTypeImageIndex, Manifests: []ocispec.Descriptor{here, absent}})
	name := tagged + "@" + index.Digest.String()
	index.Annotations = map[string]string{images.AnnotationImageName: name}
	top, err := json.Marshal(ocispec.Index{Manifests: []ocispec.Descriptor{index}})
	if err != nil {
		t.Fatal(err)
	}
	blobs["index.json"] = top
	blobs["oci-layout"] = []byte(`{"imageLayoutVersion":"1.0.0"}`)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for file, body := range blobs {
		if err := tw.WriteHeader(&tar.Header{Name: file, Mode: 0o644, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), index.Digest.String()
}

func assertNamed(t *testing.T, socket, name string) {
	t.Helper()
	if names := imageNames(t, socket); !slices.Contains(names, name) {
		t.Fatalf("%s is not recorded, have %v", name, names)
	}
}

func assertTarget(t *testing.T, socket, name, want string) {
	t.Helper()
	client := imageClient(t, socket)
	defer func() {
		_ = client.Close()
	}()
	image, err := client.ImageService().Get(namespaces.WithNamespace(t.Context(), kubeimages.Namespace), name)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if got := image.Target.Digest.String(); got != want {
		t.Fatalf("%s is %s, want %s", name, got, want)
	}
}

func seedImage(ctx context.Context, socket, ref string) error {
	client, err := containerd.New(socket, containerd.WithDefaultNamespace(kubeimages.Namespace))
	if err != nil {
		return err
	}
	defer func() {
		_ = client.Close()
	}()
	ctx = namespaces.WithNamespace(ctx, kubeimages.Namespace)
	target := digest.FromString(ref)
	if _, pinned, ok := strings.Cut(ref, "@"); ok {
		target = digest.Digest(pinned)
	}
	_, err = client.ImageService().Create(ctx, images.Image{
		Name: ref,
		Target: ocispec.Descriptor{
			MediaType: ocispec.MediaTypeImageManifest,
			Digest:    target,
			Size:      int64(len(ref)),
		},
	})
	if err != nil && !errdefs.IsAlreadyExists(err) {
		return err
	}
	return nil
}

// waitPinned waits for the last download, which ends after Process.Wait.
func waitPinned(t *testing.T, socket, name string) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); !imagePinned(t, socket, name); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s is not pinned, have %v", name, imageNames(t, socket))
		}
	}
}

func assertPinned(t *testing.T, socket string, names []string) {
	t.Helper()
	for _, name := range names {
		if !imagePinned(t, socket, name) {
			t.Fatalf("%s is not pinned in %s, have %v", name, kubeimages.Namespace, imageNames(t, socket))
		}
	}
}

func imagePinned(t *testing.T, socket, name string) bool {
	t.Helper()
	client := imageClient(t, socket)
	defer func() {
		_ = client.Close()
	}()
	ctx := namespaces.WithNamespace(t.Context(), kubeimages.Namespace)
	image, err := client.ImageService().Get(ctx, name)
	if err != nil {
		if errdefs.IsNotFound(err) {
			return false
		}
		t.Fatal(err)
	}
	return image.Labels[kubeimages.PinnedLabel] == kubeimages.PinnedValue
}

func assertAbsentFromDefaultNamespace(t *testing.T, socket, name string) {
	t.Helper()
	client, err := containerd.New(socket, containerd.WithDefaultNamespace("default"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = client.Close()
	}()
	ctx := namespaces.WithNamespace(t.Context(), "default")
	_, err = client.ImageService().Get(ctx, name)
	if err == nil {
		t.Fatalf("%s is visible outside %s", name, kubeimages.Namespace)
	}
}

func imageNames(t *testing.T, socket string) []string {
	t.Helper()
	client := imageClient(t, socket)
	defer func() {
		_ = client.Close()
	}()
	ctx := namespaces.WithNamespace(t.Context(), kubeimages.Namespace)
	listed, err := client.ImageService().List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(listed))
	for _, image := range listed {
		names = append(names, image.Name)
	}
	return names
}

func imageClient(t *testing.T, socket string) *containerd.Client {
	t.Helper()
	client, err := containerd.New(socket, containerd.WithDefaultNamespace(kubeimages.Namespace))
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func processCmdline(t *testing.T, pid int) string {
	t.Helper()
	body, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		if os.IsNotExist(err) {
			return ""
		}
		t.Fatal(err)
	}
	return string(body)
}

func kubeletRunning() bool {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		body, err := os.ReadFile("/proc/" + entry.Name() + "/cmdline")
		if err != nil || len(body) == 0 {
			continue
		}
		argv0 := strings.TrimRight(string(body), "\x00")
		if i := strings.IndexByte(argv0, 0); i >= 0 {
			argv0 = argv0[:i]
		}
		if filepath.Base(argv0) == "kubelet" {
			return true
		}
	}
	return false
}

func dockerTar(t *testing.T, ref string) []byte {
	t.Helper()
	config := []byte(`{"architecture":"amd64","os":"linux","config":{},"rootfs":{"type":"layers","diff_ids":[]}}`)
	manifest := []byte(fmt.Sprintf(`[{"Config":"config.json","RepoTags":[%q],"Layers":[]}]`, ref))
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, file := range []struct {
		name string
		body []byte
	}{
		{name: "config.json", body: config},
		{name: "manifest.json", body: manifest},
	} {
		hdr := &tar.Header{Name: file.name, Mode: 0o644, Size: int64(len(file.body))}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(file.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
