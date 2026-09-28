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

	keys, _, stamp, err := LoadKeys([]string{dir})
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
	keys, _, stamp, err := LoadKeys([]string{dir})
	if err != nil {
		t.Fatal(err)
	}
	v, err := NewVerifier(Config{Keys: keys, KeySources: []string{dir}, CacheDir: t.TempDir(), Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	v.remember("registry.example/app@sha256:"+strings.Repeat("a", 64), []byte("bundle"))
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
	// Remembered admissions survive a rotation as evidence, not as verdicts:
	// the one remembered above was not signed by the new key,
	// so it admits nothing now. The registry here does not exist, so the only way
	// to be admitted would be the cache.
	err = v.VerifyDigest(t.Context(), "registry.example/app:1", "sha256:"+strings.Repeat("a", 64))
	if err == nil {
		t.Fatal("an admission remembered under the old key set must not admit under the new one")
	}
}

// A key source caught mid-swap keeps the previous keys: the Controller swaps a
// volume mount by moving a symlink, and a read that fails while it moves must
// not deny a properly signed image. The source is read again for keyReadRetry.
func TestVerifier_SourceBackWithinTheRetryKeepsTheKeys(t *testing.T) {
	dir := t.TempDir()
	key := mustKey(t)
	src := filepath.Join(dir, "keys")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "publisher.pub"), pubPEM(t, key.Public()), 0o644); err != nil {
		t.Fatal(err)
	}
	keys, _, stamp, err := LoadKeys([]string{src})
	if err != nil {
		t.Fatal(err)
	}
	v, err := NewVerifier(Config{Keys: keys, KeySources: []string{src}, CacheDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	// The swap: the directory is gone for a moment, then back.
	if err := os.Rename(src, src+".swapping"); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		_ = os.Rename(src+".swapping", src)
	}()
	v.mu.Lock()
	v.nextCheck = time.Now().Add(-time.Second)
	v.mu.Unlock()
	if _, changed := v.refreshKeys(); changed {
		t.Fatal("a source back within the retry must not change the key set")
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.keysetID != stamp || len(v.cfg.Keys) != 1 {
		t.Fatal("the previous key set must still be in place")
	}
}
