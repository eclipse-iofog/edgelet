//go:build linux && !cgo

package data

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRuntimeIsCurrent(t *testing.T) {
	names := AssetNames
	t.Cleanup(func() { AssetNames = names })
	AssetNames = func() []string { return []string{"new.tar.zst"} }

	dataDir := t.TempDir()
	root := filepath.Join(dataDir, "data")
	check := func(want bool, state string) {
		t.Helper()
		if got := RuntimeIsCurrent(dataDir); got != want {
			t.Fatalf("%s: current = %v, want %v", state, got, want)
		}
	}
	check(false, "new node")

	writeReadyBundleDir(t, filepath.Join(root, "old"))
	if err := os.Symlink(filepath.Join(root, "old"), filepath.Join(root, "current")); err != nil {
		t.Fatal(err)
	}
	check(false, "after an upgrade")

	writeReadyBundleDir(t, filepath.Join(root, "new"))
	check(false, "after a rollback, with the bundle still on disk")

	if err := promoteCurrentBundle(dataDir, filepath.Join(root, "new")); err != nil {
		t.Fatal(err)
	}
	check(true, "after the first start")

	AssetNames = func() []string { return nil }
	check(true, "binary without a bundle")
}
