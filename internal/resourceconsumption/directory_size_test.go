//go:build !windows

package resourceconsumption

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDirectorySize_CountsHardLinkOnce(t *testing.T) {
	dir := t.TempDir()
	model := filepath.Join(dir, "model")
	if err := os.WriteFile(model, make([]byte, 1000), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ms-1", "ms-2"} {
		if err := os.Link(model, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "other"), make([]byte, 10), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := (&Manager{}).directorySize(dir); got != 1010 {
		t.Fatalf("got %d bytes, want 1010", got)
	}
}
