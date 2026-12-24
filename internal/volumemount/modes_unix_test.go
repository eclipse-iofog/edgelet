//go:build !windows

package volumemount

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// wantModes checks every file and directory in the versioned directory of a mount.
func wantModes(t *testing.T, mountPath string, dirPerm, filePerm fs.FileMode) {
	t.Helper()
	versionDir, err := filepath.EvalSymlinks(filepath.Join(mountPath, dataSymlink))
	if err != nil {
		t.Fatal(err)
	}
	files := 0
	err = filepath.WalkDir(versionDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		want := filePerm
		if entry.IsDir() {
			want = dirPerm
		} else {
			files++
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s has mode %o, want %o", path, got, want)
		}
		return nil
	})
	if err != nil || files != 2 {
		t.Fatalf("%d files, %v", files, err)
	}
}

func modeMount(version float64, kind string) []any {
	return []any{map[string]any{
		"uuid": "vm-1", "name": "app", "version": version, "type": kind,
		"data": map[string]any{"key": b64("a"), "conf/nested": b64("b")},
	}}
}

func TestVolumeMountFileModes(t *testing.T) {
	for _, tt := range []struct {
		kind     string
		vmType   VolumeMountType
		dir      string
		mainFile fs.FileMode
	}{
		{"secret", VolumeMountTypeSecret, secretsDir, 0o600},
		{"configMap", VolumeMountTypeConfigMap, configMapsDir, 0o644},
	} {
		t.Run(tt.kind, func(t *testing.T) {
			openVolumeMountStore(t)
			baseDir := t.TempDir()
			vmm := newVolumeMountManagerAt(baseDir)
			mainDir := filepath.Join(baseDir, tt.dir, "app")
			check := func(msDir string) {
				t.Helper()
				wantModes(t, mainDir, internalDirMode, tt.mainFile)
				wantModes(t, msDir, 0o755, 0o755)
			}

			vmm.ProcessVolumeMountChanges(modeMount(1, tt.kind))
			msDir := vmm.PrepareMicroserviceVolumeMount("ms-1", "app", tt.vmType)
			check(msDir)

			vmm.ProcessVolumeMountChanges(modeMount(2, tt.kind))
			check(msDir)

			// Files from an earlier version get the new modes at the next start.
			own := filepath.Join(msDir, dataSymlink, "key")
			for _, dir := range []string{mainDir, msDir} {
				versionDir, err := filepath.EvalSymlinks(filepath.Join(dir, dataSymlink))
				if err != nil {
					t.Fatal(err)
				}
				for _, path := range []string{versionDir, filepath.Join(versionDir, "key"), filepath.Join(versionDir, "conf/nested")} {
					if err := os.Chmod(path, 0o777); err != nil {
						t.Fatal(err)
					}
				}
			}
			newVolumeMountManagerAt(baseDir).init()
			check(msDir)

			// A stricter mode that the container chose is kept.
			if err := os.Chmod(own, 0o600); err != nil {
				t.Fatal(err)
			}
			newVolumeMountManagerAt(baseDir).init()
			if info, err := os.Stat(own); err != nil || info.Mode().Perm() != 0o600 {
				t.Fatalf("mode set by the container changed: %v, %v", info, err)
			}
		})
	}
}
