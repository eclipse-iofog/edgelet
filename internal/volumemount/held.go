package volumemount

import "sort"

// HeldVersion is one volume mount as the node holds it.
type HeldVersion struct {
	UUID    string `json:"uuid"`
	Version int64  `json:"version"`
}

// HeldVersions returns the version of every volume mount the node holds on disk,
// sorted by uuid. The agent reports them (volumeMountVersions), so the Controller
// can see a mount whose change never arrived and send it again.
func (vmm *VolumeMountManager) HeldVersions() []HeldVersion {
	vmm.indexLock.RLock()
	defer vmm.indexLock.RUnlock()
	out := make([]HeldVersion, 0, len(vmm.mountIndex))
	for uuid, raw := range vmm.mountIndex {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		out = append(out, HeldVersion{UUID: uuid, Version: asInt64(entry["version"])})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UUID < out[j].UUID })
	return out
}

// ResyncAll syncs every microservice's copy of every volume mount with the node's
// again: the repair for a copy found behind.
func (vmm *VolumeMountManager) ResyncAll() {
	vmm.indexLock.Lock()
	defer vmm.indexLock.Unlock()
	for _, raw := range vmm.mountIndex {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		name, _ := entry["name"].(string)
		if name == "" {
			continue
		}
		vmm.syncMicroserviceSymlinksUnsafe(name, parseVolumeMountType(entry))
	}
}

func asInt64(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	case int32:
		return int64(n)
	}
	return 0
}
