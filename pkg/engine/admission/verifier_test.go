package admission

import (
	"crypto"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A publisher key set delivered by the Controller arrives as a directory: a
// secret volume mount, with the keys as plain names next to a "..data" symlink
// and a timestamped directory. Only the keys must be read.
func TestLoadKeys_DirectoryLikeAControllerVolumeMount(t *testing.T) {
	dir := t.TempDir()
	first := mustKey(t)
	second := mustKey(t)
	versioned := filepath.Join(dir, "..2026_09_18_10_00_00.123")
	if err := os.MkdirAll(versioned, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, key := range map[string]crypto.PublicKey{"publisher-a.pub": first.Public(), "publisher-b.pub": second.Public()} {
		if err := os.WriteFile(filepath.Join(dir, name), pubPEM(t, key), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Noise that must be ignored: the versioned payload directory and a README.
	if err := os.WriteFile(filepath.Join(versioned, "publisher-a.pub"), pubPEM(t, first.Public()), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("not a key"), 0o644); err != nil {
		t.Fatal(err)
	}

	keys, stamp, err := LoadKeys([]string{dir})
	if err != nil {
		t.Fatalf("LoadKeys: %v", err)
	}
	if len(keys) != 2 {
		t.Fatalf("expected the two keys in the directory, got %d", len(keys))
	}
	if stamp == "" {
		t.Fatal("expected a keyset stamp")
	}
}

// Rotating the key set through that directory must take effect without a
// restart, and must not leave digests admitted under the old set in the cache.
func TestVerifier_PicksUpARotatedKeySet(t *testing.T) {
	dir := t.TempDir()
	old := mustKey(t)
	if err := os.WriteFile(filepath.Join(dir, "publisher.pub"), pubPEM(t, old.Public()), 0o644); err != nil {
		t.Fatal(err)
	}
	keys, stamp, err := LoadKeys([]string{dir})
	if err != nil {
		t.Fatal(err)
	}
	v, err := NewVerifier(Config{Keys: keys, KeySources: []string{dir}, CacheDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	v.remember("registry.example/app@sha256:" + strings.Repeat("a", 64))
	if _, changed := v.refreshKeys(); changed {
		t.Fatal("nothing changed yet, the key set must not be reloaded")
	}

	// The Controller replaces the key set.
	replacement := mustKey(t)
	if err := os.WriteFile(filepath.Join(dir, "publisher.pub"), pubPEM(t, replacement.Public()), 0o644); err != nil {
		t.Fatal(err)
	}
	v.mu.Lock()
	v.nextCheck = time.Now().Add(-time.Second) // due now
	v.mu.Unlock()

	newStamp, changed := v.refreshKeys()
	if !changed {
		t.Fatal("a replaced key set must be picked up")
	}
	if newStamp == stamp {
		t.Fatal("the keyset id must change with the keys")
	}
	v.mu.Lock()
	admitted := len(v.verified)
	v.mu.Unlock()
	if admitted != 0 {
		t.Fatalf("digests admitted under the old key set must be dropped, %d left", admitted)
	}
}

// A key source that cannot be read keeps the previous keys: the Controller
// swaps a volume mount by moving a symlink, and a read caught mid-swap must not
// deny a properly signed image.
func TestVerifier_UnreadableSourceKeepsThePreviousKeys(t *testing.T) {
	dir := t.TempDir()
	key := mustKey(t)
	if err := os.WriteFile(filepath.Join(dir, "publisher.pub"), pubPEM(t, key.Public()), 0o644); err != nil {
		t.Fatal(err)
	}
	keys, stamp, err := LoadKeys([]string{dir})
	if err != nil {
		t.Fatal(err)
	}
	v, err := NewVerifier(Config{Keys: keys, KeySources: []string{filepath.Join(dir, "gone")}, CacheDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	v.mu.Lock()
	v.nextCheck = time.Now().Add(-time.Second)
	v.mu.Unlock()
	if _, changed := v.refreshKeys(); changed {
		t.Fatal("an unreadable source must not change the key set")
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.keysetID != stamp || len(v.cfg.Keys) != 1 {
		t.Fatal("the previous key set must still be in place")
	}
}
