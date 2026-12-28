package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// The closures must use the build tags of the released binaries.
func TestKubeTagsMatchBuildScript(t *testing.T) {
	raw, err := os.ReadFile("../kube/scripts/build.sh")
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"fat_tags": kubeFatTags, "thin_tags": kubeThinTags} {
		m := regexp.MustCompile(`(?m)^` + name + `="([^"]+)"$`).FindSubmatch(raw)
		if m == nil {
			t.Fatalf("%s is not in build.sh", name)
		}
		if got := strings.ReplaceAll(string(m[1]), " ", ","); got != want {
			t.Errorf("%s = %s, licensegen uses %s", name, got, want)
		}
	}
}

func TestImageComponents(t *testing.T) {
	digest := strings.Repeat("ab", 32)
	got, err := imageComponents([]string{"registry.k8s.io/coredns/coredns:v1.15.0@sha256:" + digest})
	if err != nil {
		t.Fatal(err)
	}
	c := got[0]
	if c.Name != "registry.k8s.io/coredns/coredns" || c.Version != "v1.15.0" || c.Hashes[0].Content != digest {
		t.Errorf("component = %+v", c)
	}
	if want := "pkg:oci/coredns@sha256:" + digest + "?repository_url=registry.k8s.io/coredns/coredns&tag=v1.15.0"; c.PURL != want {
		t.Errorf("purl = %s, want %s", c.PURL, want)
	}
	for _, bad := range []string{
		"docker.io/library/busybox:1.37.0",
		"docker.io/library/busybox@sha256:" + digest,
		"docker.io/library/busybox:1.37.0@sha256:abc",
	} {
		if _, err := imageComponents([]string{bad}); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
}

func TestChartComponents(t *testing.T) {
	charts, err := chartComponents("..")
	if err != nil {
		t.Fatal(err)
	}
	if len(charts) != 4 {
		t.Fatalf("%d charts", len(charts))
	}
	for _, c := range charts {
		if c.Version == "" || len(c.Hashes) != 1 || strings.Contains(c.PURL, "+") {
			t.Errorf("chart = %+v", c)
		}
	}
}

func TestWriteArchive(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "edgelet-kube-airgap-images-riscv64.tar.zst")
	images := filepath.Join(dir, "images.txt")
	image := "docker.io/library/busybox:1.37.0@sha256:" + strings.Repeat("0f", 32)
	for path, body := range map[string]string{archive: "archive", images: image + "\n"} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeArchive(edgeletKube, archive, images, "v1.37.2+edgelet1", ""); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(archive + ".cdx.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Metadata struct {
			Component struct {
				PURL   string `json:"purl"`
				Hashes []struct {
					Content string `json:"content"`
				} `json:"hashes"`
			} `json:"component"`
		} `json:"metadata"`
		Components []struct {
			Name string `json:"name"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	subject := doc.Metadata.Component
	if want := "pkg:generic/edgelet-kube-airgap-images@v1.37.2%2Bedgelet1?arch=riscv64&os=linux"; subject.PURL != want {
		t.Errorf("subject = %s, want %s", subject.PURL, want)
	}
	if len(subject.Hashes) != 1 || subject.Hashes[0].Content != hashBytes([]byte("archive")) {
		t.Errorf("subject hashes = %+v", subject.Hashes)
	}
	if len(doc.Components) != 1 || doc.Components[0].Name != "docker.io/library/busybox" {
		t.Errorf("components = %+v", doc.Components)
	}
	if _, err := os.Stat(archive + ".spdx.json"); err != nil {
		t.Error(err)
	}
	if err := writeArchive(edgeletKube, archive, "", "v1", ""); err == nil {
		t.Error("an archive without an image list was accepted")
	}
}

func TestKubeStage(t *testing.T) {
	stage := t.TempDir()
	bin := filepath.Join(stage, "bin")
	if err := os.MkdirAll(filepath.Join(bin, "aux"), 0o755); err != nil {
		t.Fatal(err)
	}
	comps := []Component{}
	for name, path := range edgeletKube.staged {
		if err := os.WriteFile(filepath.Join(bin, path), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		comps = append(comps, Component{Ref: name, Name: name})
	}
	if err := os.Symlink("busybox", filepath.Join(bin, "modprobe")); err != nil {
		t.Fatal(err)
	}
	if _, err := applyStage(edgeletKube, comps, stage, "v1", "amd64"); err == nil {
		t.Fatal("a stage without the server was accepted")
	}
	for _, path := range []string{"edgelet-kube", "aux/nft"} {
		if err := os.WriteFile(filepath.Join(bin, path), []byte(path), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := applyStage(edgeletKube, comps, stage, "v1", "amd64")
	if err != nil {
		t.Fatal(err)
	}
	var added []string
	for _, c := range got {
		if edgeletKube.staged[c.Name] == "" {
			added = append(added, c.Name)
		} else if propValue(c, "edgelet:staged-sha256") != hashBytes([]byte(c.Name)) {
			t.Errorf("%s has no hash of its staged file", c.Name)
		}
	}
	if want := []string{"edgelet-kube-fat", "modprobe", "aux/nft"}; !reflect.DeepEqual(added, want) {
		t.Errorf("added = %v, want %v", added, want)
	}
}
