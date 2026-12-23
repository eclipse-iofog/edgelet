package volumemount

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/store"
)

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func newVolumeMountManagerAt(baseDir string) *VolumeMountManager {
	return &VolumeMountManager{
		baseDirectory: baseDir,
		mountIndex:    map[string]any{},
		typeCache:     map[string]VolumeMountType{},
	}
}

func openVolumeMountStore(t *testing.T) *store.DB {
	t.Helper()
	db := store.GetInstance()
	_ = db.Close()
	if err := db.Open(t.TempDir()); err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func wantFile(t *testing.T, path, content string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != content {
		t.Fatalf("%s = %q, %v; want %q", path, got, err, content)
	}
}

// Files that lost their content in a power loss are written again at the next start,
// in the main directory and in the copy that the container mounts.
func TestStartRestoresDamagedVolumeMountFiles(t *testing.T) {
	const (
		ms  = "ms-1"
		tls = "certificate"
		cfg = "port: 4222"
	)
	tests := []struct {
		name   string
		damage func(t *testing.T, mainDir, msDir string)
	}{
		{"empty files", func(t *testing.T, mainDir, msDir string) {
			for _, dir := range []string{mainDir, msDir} {
				for _, key := range []string{"tls.crt", "conf/server.conf"} {
					if err := os.Truncate(filepath.Join(dir, dataSymlink, key), 0); err != nil {
						t.Fatal(err)
					}
				}
			}
		}},
		{"missing files and links", func(t *testing.T, mainDir, msDir string) {
			for _, dir := range []string{mainDir, msDir} {
				if err := os.Remove(filepath.Join(dir, dataSymlink, "tls.crt")); err != nil {
					t.Fatal(err)
				}
				if err := os.RemoveAll(filepath.Join(dir, "conf")); err != nil {
					t.Fatal(err)
				}
			}
		}},
		{"versioned directory lost", func(t *testing.T, mainDir, msDir string) {
			for _, dir := range []string{mainDir, msDir} {
				target, err := filepath.EvalSymlinks(filepath.Join(dir, dataSymlink))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.RemoveAll(target); err != nil {
					t.Fatal(err)
				}
			}
		}},
		{"nothing written", func(t *testing.T, mainDir, msDir string) {
			for _, dir := range []string{mainDir, msDir} {
				if err := os.RemoveAll(dir); err != nil {
					t.Fatal(err)
				}
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			openVolumeMountStore(t)
			baseDir := t.TempDir()
			before := newVolumeMountManagerAt(baseDir)
			before.ProcessVolumeMountChanges([]any{map[string]any{
				"uuid": "vm-1", "name": "nats-tls", "version": float64(1), "type": "secret",
				"data": map[string]any{"tls.crt": b64(tls), "conf/server.conf": b64(cfg)},
			}})
			msDir := before.PrepareMicroserviceVolumeMount(ms, "nats-tls", VolumeMountTypeSecret)
			mainDir := filepath.Join(baseDir, secretsDir, "nats-tls")
			tt.damage(t, mainDir, msDir)

			after := newVolumeMountManagerAt(baseDir)
			after.init()
			after.PrepareMicroserviceVolumeMount(ms, "nats-tls", VolumeMountTypeSecret)

			wantFile(t, filepath.Join(mainDir, "tls.crt"), tls)
			wantFile(t, filepath.Join(mainDir, "conf/server.conf"), cfg)
			wantFile(t, filepath.Join(msDir, "tls.crt"), tls)
			wantFile(t, filepath.Join(msDir, "conf/server.conf"), cfg)
		})
	}
}

// A container can have a single file mounted, so a repair must keep its path and inode.
func TestStartRepairsInPlaceAndLeavesIntactFilesAlone(t *testing.T) {
	openVolumeMountStore(t)
	baseDir := t.TempDir()
	vmm := newVolumeMountManagerAt(baseDir)
	vmm.ProcessVolumeMountChanges([]any{map[string]any{
		"uuid": "vm-1", "name": "app", "version": float64(1), "type": "configMap",
		"data": map[string]any{"damaged": b64("a"), "intact": b64("b"), "empty": b64("")},
	}})
	msDir := vmm.PrepareMicroserviceVolumeMount("ms-1", "app", VolumeMountTypeConfigMap)
	stat := func(key string) os.FileInfo {
		t.Helper()
		info, err := os.Stat(filepath.Join(msDir, key))
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	target, err := os.Readlink(filepath.Join(msDir, dataSymlink))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(filepath.Join(msDir, "damaged"), 0); err != nil {
		t.Fatal(err)
	}
	damaged, intact, empty := stat("damaged"), stat("intact"), stat("empty")

	newVolumeMountManagerAt(baseDir).init()

	if got, err := os.Readlink(filepath.Join(msDir, dataSymlink)); err != nil || got != target {
		t.Fatalf("versioned directory changed from %s to %s (%v)", target, got, err)
	}
	if !os.SameFile(damaged, stat("damaged")) {
		t.Fatal("the repaired file is a new inode")
	}
	wantFile(t, filepath.Join(msDir, "damaged"), "a")
	for key, before := range map[string]os.FileInfo{"intact": intact, "empty": empty} {
		if after := stat(key); !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
			t.Fatalf("intact file %q was written again", key)
		}
	}
}

// A copy that was interrupted before ..data was set must not be used as it is.
func TestPrepareCompletesInterruptedCopy(t *testing.T) {
	openVolumeMountStore(t)
	baseDir := t.TempDir()
	vmm := newVolumeMountManagerAt(baseDir)
	vmm.ProcessVolumeMountChanges([]any{map[string]any{
		"uuid": "vm-1", "name": "app", "version": float64(1), "type": "configMap",
		"data": map[string]any{"a": b64("1"), "b": b64("2")},
	}})
	version, err := os.Readlink(filepath.Join(baseDir, configMapsDir, "app", dataSymlink))
	if err != nil {
		t.Fatal(err)
	}
	msDir := vmm.getMountPath("ms-1", "app", VolumeMountTypeConfigMap)
	if err := os.MkdirAll(filepath.Join(msDir, version), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(msDir, version, "a"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	vmm.PrepareMicroserviceVolumeMount("ms-1", "app", VolumeMountTypeConfigMap)

	wantFile(t, filepath.Join(msDir, "a"), "1")
	wantFile(t, filepath.Join(msDir, "b"), "2")
}

func TestContentLost(t *testing.T) {
	tests := []struct {
		name, have, want string
		lost             bool
	}{
		{"same", "abc", "abc", false},
		{"empty", "", "abc", true},
		{"cut off", "ab", "abc", true},
		{"zero bytes", "a\x00\x00", "abc", true},
		{"other content", "axc", "abc", false},
		{"other content of an earlier version", "v1", "v2-new", false},
		{"longer", "abcd", "abc", false},
		{"both empty", "", "", false},
	}
	for _, tt := range tests {
		if got := contentLost([]byte(tt.have), tt.want); got != tt.lost {
			t.Errorf("%s: contentLost(%q, %q) = %v, want %v", tt.name, tt.have, tt.want, got, tt.lost)
		}
	}
}

// A container can write to its copy, or still use an earlier version of the mount.
func TestStartKeepsChangedFilesInMicroserviceCopy(t *testing.T) {
	openVolumeMountStore(t)
	baseDir := t.TempDir()
	vmm := newVolumeMountManagerAt(baseDir)
	vmm.ProcessVolumeMountChanges([]any{map[string]any{
		"uuid": "vm-1", "name": "app", "version": float64(1), "type": "configMap",
		"data": map[string]any{"app.conf": b64("port: 1"), "../outside": b64("x")},
	}})
	msDir := vmm.PrepareMicroserviceVolumeMount("ms-1", "app", VolumeMountTypeConfigMap)
	mainDir := filepath.Join(baseDir, configMapsDir, "app")
	for _, dir := range []string{msDir, mainDir} {
		if err := os.WriteFile(filepath.Join(dir, dataSymlink, "app.conf"), []byte("port: 2"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	newVolumeMountManagerAt(baseDir).init()

	wantFile(t, filepath.Join(msDir, "app.conf"), "port: 2")
	wantFile(t, filepath.Join(mainDir, "app.conf"), "port: 1")
	if _, err := os.Stat(filepath.Join(msDir, "outside")); !os.IsNotExist(err) {
		t.Fatalf("a key outside the versioned directory was written: %v", err)
	}
}
