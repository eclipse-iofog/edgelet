//go:build linux && !cgo

package data

import (
	"os"
	"path/filepath"
	"testing"
)

// The runtime PATH must survive the pruning of the bundle it was built from:
// it names the bundle through data/current, which every upgrade moves.
func TestStableBundlePathFollowsCurrent(t *testing.T) {
	root := t.TempDir()
	oldDir := filepath.Join(root, "aaaa")
	newDir := filepath.Join(root, "bbbb")
	for _, d := range []string{oldDir, newDir} {
		if err := os.MkdirAll(filepath.Join(d, "bin", "aux"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	current := filepath.Join(root, "current")
	if err := os.Symlink(oldDir, current); err != nil {
		t.Fatal(err)
	}
	if got := stableBundlePath(root, oldDir); got != current {
		t.Fatalf("bundle pointed at by current: got %q, want %q", got, current)
	}
	// Another bundle than current (a rollback in progress): its own path.
	if got := stableBundlePath(root, newDir); got != newDir {
		t.Fatalf("bundle not pointed at by current: got %q, want %q", got, newDir)
	}
	// No current symlink at all: the bundle's own path, as before.
	_ = os.Remove(current)
	if got := stableBundlePath(root, oldDir); got != oldDir {
		t.Fatalf("no current: got %q, want %q", got, oldDir)
	}
}
