package volumemount

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
)

func newTestVMM(t *testing.T) *VolumeMountManager {
	t.Helper()
	vmm := &VolumeMountManager{
		baseDirectory: filepath.Join(t.TempDir(), volumesDir),
		mountIndex:    make(map[string]any),
		typeCache:     make(map[string]VolumeMountType),
	}
	if err := os.MkdirAll(vmm.baseDirectory, internalDirMode); err != nil {
		t.Fatal(err)
	}
	return vmm
}

func data(v string) map[string]any {
	return map[string]any{"key": base64.StdEncoding.EncodeToString([]byte(v))}
}

func tracked(vmm *VolumeMountManager, uuid, ms string) bool {
	entry, _ := vmm.mountIndex[uuid].(map[string]any)
	list, _ := entry["microservices"].([]any)
	for _, m := range list {
		if m == ms {
			return true
		}
	}
	return false
}

// A copy that is already current when its container is recreated must still be
// tracked, or no later update of the volume reaches it.
func TestPrepareFastPathTracksTheMicroservice(t *testing.T) {
	vmm := newTestVMM(t)
	const uuid, name, ms = "vm-1", "nats-jwt-dir-node", "ms-nats"
	main := filepath.Join(vmm.baseDirectory, configMapsDir, name)
	if _, err := vmm.createMainStructureFromData(main, data("v1"), VolumeMountTypeConfigMap, false); err != nil {
		t.Fatal(err)
	}
	vmm.mountIndex[uuid] = map[string]any{"name": name, "type": "configMap", "microservices": []any{}}
	vmm.PrepareMicroserviceVolumeMount(ms, name, VolumeMountTypeConfigMap) // slow path: copies, tracks
	vmm.mountIndex[uuid].(map[string]any)["microservices"] = []any{}       // the list lost, as after a restart
	vmm.PrepareMicroserviceVolumeMount(ms, name, VolumeMountTypeConfigMap) // fast path
	if !tracked(vmm, uuid, ms) {
		t.Fatal("the fast path left the microservice untracked")
	}
}

// The lab node's case: an untracked copy left at an old version while the
// volume moved on. At start the manager tracks it and brings it up to date.
func TestRetrackSyncsAStaleUntrackedCopy(t *testing.T) {
	vmm := newTestVMM(t)
	const uuid, name, ms = "vm-2", "nats-server-conf-node", "ms-nats"
	main := filepath.Join(vmm.baseDirectory, configMapsDir, name)
	if _, err := vmm.createMainStructureFromData(main, data("v1"), VolumeMountTypeConfigMap, false); err != nil {
		t.Fatal(err)
	}
	vmm.mountIndex[uuid] = map[string]any{"name": name, "type": "configMap", "microservices": []any{}}
	copyPath := vmm.PrepareMicroserviceVolumeMount(ms, name, VolumeMountTypeConfigMap)
	vmm.mountIndex[uuid].(map[string]any)["microservices"] = []any{}
	v2, err := vmm.createMainStructureFromData(main, data("v2"), VolumeMountTypeConfigMap, true)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.Readlink(filepath.Join(copyPath, dataSymlink)); got == v2 {
		t.Fatal("setup: the copy should still be at v1")
	}
	vmm.retrackExistingMounts()
	if !tracked(vmm, uuid, ms) {
		t.Fatal("not tracked after the start-up scan")
	}
	if got, _ := os.Readlink(filepath.Join(copyPath, dataSymlink)); got != v2 {
		t.Fatalf("the copy points at %q, not the current %q", got, v2)
	}
	b, err := os.ReadFile(filepath.Join(copyPath, "key"))
	if err != nil || string(b) != "v2" {
		t.Fatalf("the copy reads %q (%v), not v2", b, err)
	}
}
