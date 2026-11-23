package edgeguard

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
)

// fingerprintDiff names each section of the stable fingerprint that differs,
// with its value before and after. Both sides are compared in the form that is
// hashed, so what the hash ignores (link state, PCI bridges, the core count) never
// shows.
func fingerprintDiff(previous, current FingerprintPayload) []string {
	prev := normalizeFingerprintPayload(identityPayload(previous))
	cur := normalizeFingerprintPayload(identityPayload(current))
	sections := []struct {
		name       string
		before, at any
	}{
		{"system", prev.System, cur.System},
		{"bios", prev.BIOS, cur.BIOS},
		{"motherboard", prev.Motherboard, cur.Motherboard},
		{"cpu", prev.CPU, cur.CPU},
		{"pciDevices", prev.PCIDevices, cur.PCIDevices},
		{"rootDisk", prev.RootDisk, cur.RootDisk},
		{"primaryNICs", prev.PrimaryNICs, cur.PrimaryNICs},
		{"usbDevices", prev.USBDevices, cur.USBDevices},
		{"platformDevices", prev.PlatformDevices, cur.PlatformDevices},
		{"optional", prev.Optional, cur.Optional},
	}
	changed := make([]string, 0)
	for _, s := range sections {
		if reflect.DeepEqual(s.before, s.at) {
			continue
		}
		before, _ := json.Marshal(s.before)
		after, _ := json.Marshal(s.at)
		changed = append(changed, fmt.Sprintf("%s: %s -> %s", s.name, before, after))
	}
	return changed
}

func logFingerprintDiff(previous, current FingerprintPayload) {
	changed := fingerprintDiff(previous, current)
	if len(changed) == 0 {
		return
	}
	names := make([]string, 0, len(changed))
	for _, c := range changed {
		names = append(names, c[:strings.Index(c, ":")])
	}
	logging.LogWarn(moduleName, fmt.Sprintf("Fingerprint diff detected in fields: %s", strings.Join(names, ", ")))
	for _, c := range changed {
		logging.LogWarn(moduleName, "Fingerprint changed: "+c)
	}
}
