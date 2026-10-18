package volumemount

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestHeldVersions(t *testing.T) {
	vmm := &VolumeMountManager{mountIndex: map[string]any{
		"b": map[string]any{"name": "nats-jwt-dir-n", "version": float64(7)},
		"a": map[string]any{"name": "nats-server-conf-n", "version": int64(3)},
		"x": "not a mount",
	}}
	got := vmm.HeldVersions()
	if len(got) != 2 || got[0] != (HeldVersion{UUID: "a", Version: 3}) || got[1] != (HeldVersion{UUID: "b", Version: 7}) {
		t.Fatalf("got %+v", got)
	}
}

func TestCleanupKeepsTheVersionInUse(t *testing.T) {
	dir := t.TempDir()
	mk := func(name string, age time.Duration) {
		p := filepath.Join(dir, name)
		if err := os.Mkdir(p, 0o755); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	mk("..2026_10_18_13_54_03.338157555", time.Hour) // in use, older
	mk("..2026_10_18_13_50_00.000000000", 2*time.Hour)
	mk("..stray", 0) // newer, not in use
	if err := os.Symlink("..2026_10_18_13_54_03.338157555", filepath.Join(dir, "..data")); err != nil {
		t.Fatal(err)
	}
	(&VolumeMountManager{}).cleanupOldVersions(dir)
	entries, _ := os.ReadDir(dir)
	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}
	if len(left) != 2 || left[0] != "..2026_10_18_13_54_03.338157555" || left[1] != "..data" {
		t.Fatalf("left %v, want only the version in use and ..data", left)
	}
}
