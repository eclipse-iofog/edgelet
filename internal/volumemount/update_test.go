package volumemount

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func appMount(version int, data map[string]any) []any {
	return []any{map[string]any{"uuid": "vm-1", "name": "app", "version": float64(version), "type": "configMap", "data": data}}
}

func versionDirs(t *testing.T, mountPath string) int {
	t.Helper()
	entries, err := os.ReadDir(mountPath)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), "..") {
			count++
		}
	}
	return count
}

// A container start and an update of its volume mount can happen at the same time.
func TestPrepareDuringUpdateEndsWithNewVersion(t *testing.T) {
	openVolumeMountStore(t)
	vmm := newVolumeMountManagerAt(t.TempDir())
	vmm.ProcessVolumeMountChanges(appMount(1, map[string]any{"key": b64("1")}))
	msDir := vmm.PrepareMicroserviceVolumeMount("ms-1", "app", VolumeMountTypeConfigMap)
	for version := 2; version <= 200; version++ {
		content := fmt.Sprint(version)
		if err := os.RemoveAll(msDir); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Go(func() { vmm.PrepareMicroserviceVolumeMount("ms-1", "app", VolumeMountTypeConfigMap) })
		wg.Go(func() { vmm.ProcessVolumeMountChanges(appMount(version, map[string]any{"key": b64(content)})) })
		wg.Wait()
		wantFile(t, filepath.Join(msDir, "key"), content)
	}
}

func TestUpdateChangesKeyBetweenFileAndDirectory(t *testing.T) {
	openVolumeMountStore(t)
	baseDir := t.TempDir()
	vmm := newVolumeMountManagerAt(baseDir)
	vmm.ProcessVolumeMountChanges(appMount(1, map[string]any{"a": b64("file"), "old/x": b64("x")}))
	msDir := vmm.PrepareMicroserviceVolumeMount("ms-1", "app", VolumeMountTypeConfigMap)
	mainDir := filepath.Join(baseDir, configMapsDir, "app")

	vmm.ProcessVolumeMountChanges(appMount(2, map[string]any{"a/b": b64("nested")}))
	for _, dir := range []string{mainDir, msDir} {
		wantFile(t, filepath.Join(dir, "a/b"), "nested")
		if _, err := os.Lstat(filepath.Join(dir, "old")); !os.IsNotExist(err) {
			t.Fatalf("directory of a removed key is still there: %v", err)
		}
	}

	vmm.ProcessVolumeMountChanges(appMount(3, map[string]any{"a": b64("file again")}))
	for _, dir := range []string{mainDir, msDir} {
		wantFile(t, filepath.Join(dir, "a"), "file again")
		if n := versionDirs(t, dir); n != 1 {
			t.Fatalf("%d versioned directories in %s, want 1", n, dir)
		}
	}
}

// The clock of a node can go back, so the newest directory is not always the current one.
func TestUpdateKeepsCurrentVersionWhenClockGoesBack(t *testing.T) {
	openVolumeMountStore(t)
	baseDir := t.TempDir()
	vmm := newVolumeMountManagerAt(baseDir)
	vmm.ProcessVolumeMountChanges(appMount(1, map[string]any{"key": b64("1")}))
	msDir := vmm.PrepareMicroserviceVolumeMount("ms-1", "app", VolumeMountTypeConfigMap)
	mainDir := filepath.Join(baseDir, configMapsDir, "app")
	future := time.Now().Add(24 * time.Hour)
	for _, dir := range []string{mainDir, msDir} {
		versionDir, err := filepath.EvalSymlinks(filepath.Join(dir, dataSymlink))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(versionDir, future, future); err != nil {
			t.Fatal(err)
		}
	}

	vmm.ProcessVolumeMountChanges(appMount(2, map[string]any{"key": b64("2")}))

	for _, dir := range []string{mainDir, msDir} {
		wantFile(t, filepath.Join(dir, "key"), "2")
		if n := versionDirs(t, dir); n != 1 {
			t.Fatalf("%d versioned directories in %s, want 1", n, dir)
		}
	}
}

// A key that cannot be linked must not keep the other keys or old versions back.
func TestUpdateContinuesWhenOneKeyIsBlocked(t *testing.T) {
	openVolumeMountStore(t)
	vmm := newVolumeMountManagerAt(t.TempDir())
	vmm.ProcessVolumeMountChanges(appMount(1, map[string]any{"a": b64("1"), "b": b64("1"), "gone": b64("1")}))
	msDir := vmm.PrepareMicroserviceVolumeMount("ms-1", "app", VolumeMountTypeConfigMap)
	if err := os.Remove(filepath.Join(msDir, "a")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(msDir, "a/own"), 0o750); err != nil {
		t.Fatal(err)
	}

	vmm.ProcessVolumeMountChanges(appMount(2, map[string]any{"a": b64("2"), "b": b64("2")}))

	wantFile(t, filepath.Join(msDir, "b"), "2")
	if _, err := os.Lstat(filepath.Join(msDir, "gone")); !os.IsNotExist(err) {
		t.Fatalf("removed key is still there: %v", err)
	}
	if n := versionDirs(t, msDir); n != 1 {
		t.Fatalf("%d versioned directories, want 1", n)
	}
}

func TestResolveKeyPathReturnsVersionedFile(t *testing.T) {
	openVolumeMountStore(t)
	vmm := newVolumeMountManagerAt(t.TempDir())
	vmm.ProcessVolumeMountChanges(appMount(1, map[string]any{"conf/app": b64("1")}))
	msDir := vmm.PrepareMicroserviceVolumeMount("ms-1", "app", VolumeMountTypeConfigMap)
	got, err := ResolveKeyPath(msDir, "conf/app")
	if err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(filepath.Join(msDir, "conf/app"))
	if err != nil || got != want {
		t.Fatalf("ResolveKeyPath = %q, want %q (%v)", got, want, err)
	}
}

// The first start of a microservice registers it during the update.
func TestFirstPrepareDuringUpdateEndsWithNewVersion(t *testing.T) {
	openVolumeMountStore(t)
	vmm := newVolumeMountManagerAt(t.TempDir())
	vmm.ProcessVolumeMountChanges(appMount(1, map[string]any{"key": b64("1")}))
	for version := 2; version <= 200; version++ {
		content, ms := fmt.Sprint(version), fmt.Sprintf("ms-%d", version)
		var msDir string
		var wg sync.WaitGroup
		wg.Go(func() { msDir = vmm.PrepareMicroserviceVolumeMount(ms, "app", VolumeMountTypeConfigMap) })
		wg.Go(func() { vmm.ProcessVolumeMountChanges(appMount(version, map[string]any{"key": b64(content)})) })
		wg.Wait()
		wantFile(t, filepath.Join(msDir, "key"), content)
		vmm.CleanupMicroserviceVolumes(ms)
	}
}

// After a restart of Edgelet the copy can be older than the previous version.
func TestPrepareReplacesOlderCopy(t *testing.T) {
	for _, tt := range []struct {
		name, oldKey, newKey string
	}{
		{"file to directory", "a", "a/b"},
		{"directory to file", "a/b", "a"},
		{"renamed", "a", "b"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			openVolumeMountStore(t)
			baseDir := t.TempDir()
			vmm := newVolumeMountManagerAt(baseDir)
			vmm.ProcessVolumeMountChanges(appMount(1, map[string]any{tt.oldKey: b64("1")}))
			msDir := vmm.PrepareMicroserviceVolumeMount("ms-1", "app", VolumeMountTypeConfigMap)

			after := newVolumeMountManagerAt(baseDir)
			after.init()
			after.ProcessVolumeMountChanges(appMount(2, map[string]any{tt.newKey: b64("2")}))
			after.PrepareMicroserviceVolumeMount("ms-1", "app", VolumeMountTypeConfigMap)

			wantFile(t, filepath.Join(msDir, tt.newKey), "2")
			if got, err := os.ReadFile(filepath.Join(msDir, tt.oldKey)); err == nil {
				t.Fatalf("old key still has content %q", got)
			}
			if n := versionDirs(t, msDir); n != 1 {
				t.Fatalf("%d versioned directories, want 1", n)
			}
		})
	}
}

func TestPrepareCopiesAgainWhenVersionIsGone(t *testing.T) {
	openVolumeMountStore(t)
	vmm := newVolumeMountManagerAt(t.TempDir())
	vmm.ProcessVolumeMountChanges(appMount(1, map[string]any{"key": b64("1")}))
	msDir := vmm.PrepareMicroserviceVolumeMount("ms-1", "app", VolumeMountTypeConfigMap)
	versionDir, err := filepath.EvalSymlinks(filepath.Join(msDir, dataSymlink))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(versionDir); err != nil {
		t.Fatal(err)
	}
	vmm.PrepareMicroserviceVolumeMount("ms-1", "app", VolumeMountTypeConfigMap)
	wantFile(t, filepath.Join(msDir, "key"), "1")
}

// A volume mount can arrive while the container that uses it starts.
func TestVolumeMountThatArrivesLateGetsUpdates(t *testing.T) {
	openVolumeMountStore(t)
	vmm := newVolumeMountManagerAt(t.TempDir())
	for i := 1; i <= 100; i++ {
		name, ms := fmt.Sprintf("app-%d", i), fmt.Sprintf("ms-%d", i)
		change := func(version int, content string) {
			vmm.ProcessVolumeMountChanges([]any{map[string]any{
				"uuid": name, "name": name, "version": float64(version), "type": "configMap", "data": map[string]any{"key": b64(content)},
			}})
		}
		var msDir string
		var wg sync.WaitGroup
		wg.Go(func() { msDir = vmm.PrepareMicroserviceVolumeMount(ms, name, VolumeMountTypeConfigMap) })
		wg.Go(func() { change(1, "1") })
		wg.Wait()
		if _, err := os.Stat(filepath.Join(msDir, "key")); err != nil {
			continue // the container started before the volume mount arrived
		}
		change(2, "2")
		wantFile(t, filepath.Join(msDir, "key"), "2")
	}
}

// A container keeps running while Edgelet restarts, and must get later changes.
func TestUpdateAfterRestartReachesRunningMicroservice(t *testing.T) {
	certs := func(content string) map[string]any {
		return map[string]any{"tls.crt": b64(content), "tls.key": b64(content + " key"), "ca.crt": b64("ca")}
	}
	openVolumeMountStore(t)
	baseDir := t.TempDir()
	vmm := newVolumeMountManagerAt(baseDir)
	vmm.ProcessVolumeMountChanges(appMount(1, certs("old")))
	msDir := vmm.PrepareMicroserviceVolumeMount("ms-1", "app", VolumeMountTypeConfigMap)
	mounted, err := os.Stat(msDir)
	if err != nil {
		t.Fatal(err)
	}

	// The first start syncs the mounts without a change, and the list of microservices
	// that it saves does not have the running one.
	for range 2 {
		vmm = newVolumeMountManagerAt(baseDir)
		vmm.init()
		vmm.ProcessVolumeMountChanges(appMount(1, certs("old")))
	}
	vmm.ProcessVolumeMountChanges(appMount(2, certs("new")))

	wantFile(t, filepath.Join(msDir, "tls.crt"), "new")
	wantFile(t, filepath.Join(msDir, "tls.key"), "new key")
	if now, err := os.Stat(msDir); err != nil || !os.SameFile(mounted, now) {
		t.Fatalf("the mounted directory was replaced: %v", err)
	}
	if n := versionDirs(t, msDir); n != 1 {
		t.Fatalf("%d versioned directories, want 1", n)
	}
}

// A node on which an earlier version left a copy behind gets it right at the next start.
func TestStartUpdatesOlderCopy(t *testing.T) {
	for _, tt := range []struct{ name, oldKey, newKey string }{
		{"same key", "a", "a"},
		{"renamed", "a", "b"},
		{"file to directory", "a", "a/b"},
		{"directory to file", "a/b", "a"},
		{"nested directory to file", "a/b/c", "a"},
		{"renamed in a directory", "conf/b", "conf/a"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			openVolumeMountStore(t)
			baseDir := t.TempDir()
			vmm := newVolumeMountManagerAt(baseDir)
			vmm.ProcessVolumeMountChanges(appMount(1, map[string]any{tt.oldKey: b64("1")}))
			msDir := vmm.PrepareMicroserviceVolumeMount("ms-1", "app", VolumeMountTypeConfigMap)
			// Move the copy away during the update, so that the update misses it.
			aside := filepath.Join(t.TempDir(), "aside")
			if err := os.Rename(msDir, aside); err != nil {
				t.Fatal(err)
			}
			vmm.ProcessVolumeMountChanges(appMount(2, map[string]any{tt.newKey: b64("2")}))
			if err := os.Rename(aside, msDir); err != nil {
				t.Fatal(err)
			}
			own := filepath.Join(msDir, "own")
			if err := os.WriteFile(own, []byte("own"), 0o600); err != nil {
				t.Fatal(err)
			}

			newVolumeMountManagerAt(baseDir).init()

			wantFile(t, filepath.Join(msDir, tt.newKey), "2")
			wantFile(t, own, "own")
			if strings.HasPrefix(tt.name, "renamed") {
				if _, err := os.Lstat(filepath.Join(msDir, tt.oldKey)); !os.IsNotExist(err) {
					t.Fatalf("link of the removed key is still there: %v", err)
				}
			}
			if n := versionDirs(t, msDir); n != 1 {
				t.Fatalf("%d versioned directories, want 1", n)
			}
		})
	}
}

// A restart without a change must not touch the files: router and NATS reload when
// something in the directory changes.
func TestStartWithoutChangeLeavesCopyAlone(t *testing.T) {
	openVolumeMountStore(t)
	baseDir := t.TempDir()
	vmm := newVolumeMountManagerAt(baseDir)
	data := map[string]any{"key": b64("1"), "conf/app": b64("2")}
	vmm.ProcessVolumeMountChanges(appMount(1, data))
	msDir := vmm.PrepareMicroserviceVolumeMount("ms-1", "app", VolumeMountTypeConfigMap)
	state := func() string {
		t.Helper()
		var all strings.Builder
		err := filepath.WalkDir(msDir, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintln(&all, path, info.Mode(), info.ModTime().UnixNano())
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return all.String()
	}
	before := state()

	after := newVolumeMountManagerAt(baseDir)
	after.init()
	after.ProcessVolumeMountChanges(appMount(1, data))

	if got := state(); got != before {
		t.Fatalf("copy changed:\n%s\nwant:\n%s", got, before)
	}
}

func TestVolumeMountThatIsAddedAgainReachesRunningMicroservice(t *testing.T) {
	openVolumeMountStore(t)
	vmm := newVolumeMountManagerAt(t.TempDir())
	vmm.ProcessVolumeMountChanges(appMount(1, map[string]any{"key": b64("1")}))
	msDir := vmm.PrepareMicroserviceVolumeMount("ms-1", "app", VolumeMountTypeConfigMap)

	vmm.ProcessVolumeMountChanges(nil)
	wantFile(t, filepath.Join(msDir, "key"), "1")
	vmm.ProcessVolumeMountChanges(appMount(1, map[string]any{"key": b64("2")}))

	wantFile(t, filepath.Join(msDir, "key"), "2")
}
