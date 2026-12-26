package hf

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/modelpull"
)

type recordingDisk struct{ needed []int64 }

func (d *recordingDisk) Ensure(needed int64) error {
	d.needed = append(d.needed, needed)
	return nil
}

func downloads(f *hubFixture, name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, p := range f.resolvePaths {
		if strings.HasSuffix(p, "/"+name) {
			n++
		}
	}
	return n
}

func shardFixture() *hubFixture {
	return newHubFixture("acme/shards", map[string][]byte{
		"model-1.safetensors": []byte("first-shard"),
		"model-2.safetensors": []byte("second-shard"),
	})
}

func shardRequest(t *testing.T, f *hubFixture, root string, disk modelpull.DiskGuard) modelpull.Request {
	t.Helper()
	_, reg := startHub(t, f)
	return modelpull.Request{Name: "shards", Repo: f.repo, Revision: "main", Registry: reg, ModelsRoot: root, Disk: disk}
}

func TestPull_RetryKeepsFinishedFiles(t *testing.T) {
	f := shardFixture()
	f.failAfter["model-2.safetensors"] = 6
	disk := &recordingDisk{}
	root := t.TempDir()
	req := shardRequest(t, f, root, disk)

	if _, err := (&Adapter{}).Pull(context.Background(), req); err == nil {
		t.Fatal("the first pull must fail")
	}
	if _, err := (&Adapter{}).Pull(context.Background(), req); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if n := downloads(f, "model-1.safetensors"); n != 1 {
		t.Fatalf("a finished file was downloaded %d times", n)
	}
	// 11 + 12 bytes at first. The retry misses the last 6 bytes.
	if !slices.Equal(disk.needed, []int64{23, 6}) {
		t.Fatalf("disk check: got %v, want [23 6]", disk.needed)
	}
	content := modelpull.ContentDir(root, "shards")
	got, err := os.ReadFile(filepath.Join(content, "model-2.safetensors"))
	if err != nil || string(got) != "second-shard" {
		t.Fatalf("resumed file: %q, %v", got, err)
	}
	entries, err := os.ReadDir(content)
	if err != nil || len(entries) != 2 {
		t.Fatalf("content must hold only the model files: %v, %v", entries, err)
	}
}

func TestPull_NewCommitDoesNotUseOldFiles(t *testing.T) {
	f := shardFixture()
	f.failAfter["model-2.safetensors"] = 6
	root := t.TempDir()
	req := shardRequest(t, f, root, nil)
	if _, err := (&Adapter{}).Pull(context.Background(), req); err == nil {
		t.Fatal("the first pull must fail")
	}

	f.mu.Lock()
	f.sha = strings.Repeat("b", 40)
	f.files["model-1.safetensors"] = []byte("FIRST-SHARD")
	f.files["model-2.safetensors"] = []byte("SECOND-SHARD")
	f.mu.Unlock()
	if _, err := (&Adapter{}).Pull(context.Background(), req); err != nil {
		t.Fatalf("pull of the new commit: %v", err)
	}
	for name, want := range map[string]string{"model-1.safetensors": "FIRST-SHARD", "model-2.safetensors": "SECOND-SHARD"} {
		got, err := os.ReadFile(filepath.Join(modelpull.ContentDir(root, "shards"), name))
		if err != nil || string(got) != want {
			t.Fatalf("%s: got %q, %v, want %q", name, got, err, want)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if last := f.resolvePaths[len(f.resolvePaths)-1]; !strings.Contains(last, f.sha) {
		t.Fatalf("files must come from the resolved commit, got %s", last)
	}
}

func TestPull_FinishesCompletePartialFile(t *testing.T) {
	f := shardFixture()
	f.failAfter["model-2.safetensors"] = 6
	root := t.TempDir()
	req := shardRequest(t, f, root, nil)
	if _, err := (&Adapter{}).Pull(context.Background(), req); err == nil {
		t.Fatal("the first pull must fail")
	}
	partial := filepath.Join(modelpull.ContentStagingDir(root, "shards"), "model-2.safetensors"+modelpull.IncompleteExt)
	if err := os.WriteFile(partial, []byte("second-shard"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Adapter{}).Pull(context.Background(), req); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if n := downloads(f, "model-2.safetensors"); n != 1 {
		t.Fatalf("a complete file was requested again: %d requests", n)
	}
}
