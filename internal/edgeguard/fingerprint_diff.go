package edgeguard

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Sections of the fingerprint. The names appear in the log and in the warning message.
const (
	sectionSystem     = "system"
	sectionBIOS       = "bios"
	sectionBoard      = "motherboard"
	sectionCPU        = "cpu"
	sectionPCI        = "pciDevices"
	sectionPlatform   = "platformDevices"
	sectionRootDisk   = "rootDisk"
	sectionNICs       = "primaryNICs"
	sectionUSB        = "usbDevices"
	sectionMemory     = "memoryModules"
	sectionSecureBoot = "secureBoot"
	sectionTPM        = "tpm"
	sectionMachineID  = "machineId"
)

// fingerprintSection is one part of the fingerprint that is compared on its own.
type fingerprintSection struct {
	name string
	// value returns what identifies the hardware. Live state is left out.
	value func(FingerprintPayload) any
	// take copies the section from another fingerprint.
	take func(to *FingerprintPayload, from FingerprintPayload)
}

var fingerprintSections = []fingerprintSection{
	{sectionSystem,
		func(p FingerprintPayload) any { return p.System },
		func(to *FingerprintPayload, from FingerprintPayload) { to.System = from.System }},
	{sectionBIOS,
		func(p FingerprintPayload) any { return p.BIOS },
		func(to *FingerprintPayload, from FingerprintPayload) { to.BIOS = from.BIOS }},
	{sectionBoard,
		func(p FingerprintPayload) any { return p.Motherboard },
		func(to *FingerprintPayload, from FingerprintPayload) { to.Motherboard = from.Motherboard }},
	{sectionCPU,
		func(p FingerprintPayload) any { return p.CPU },
		func(to *FingerprintPayload, from FingerprintPayload) { to.CPU = from.CPU }},
	{sectionPCI,
		func(p FingerprintPayload) any { return p.PCIDevices },
		func(to *FingerprintPayload, from FingerprintPayload) { to.PCIDevices = from.PCIDevices }},
	{sectionPlatform,
		func(p FingerprintPayload) any { return p.PlatformDevices },
		func(to *FingerprintPayload, from FingerprintPayload) { to.PlatformDevices = from.PlatformDevices }},
	{sectionRootDisk,
		func(p FingerprintPayload) any { return p.RootDisks },
		func(to *FingerprintPayload, from FingerprintPayload) { to.RootDisks = from.RootDisks }},
	{sectionNICs,
		func(p FingerprintPayload) any { return nicIdentities(p.PrimaryNICs) },
		func(to *FingerprintPayload, from FingerprintPayload) { to.PrimaryNICs = from.PrimaryNICs }},
	{sectionUSB,
		func(p FingerprintPayload) any { return p.USBDevices },
		func(to *FingerprintPayload, from FingerprintPayload) { to.USBDevices = from.USBDevices }},
	{sectionMemory,
		func(p FingerprintPayload) any { return p.Optional.MemoryModules },
		func(to *FingerprintPayload, from FingerprintPayload) {
			to.Optional.MemoryModules = from.Optional.MemoryModules
		}},
	{sectionSecureBoot,
		func(p FingerprintPayload) any { return p.Optional.Firmware },
		func(to *FingerprintPayload, from FingerprintPayload) { to.Optional.Firmware = from.Optional.Firmware }},
	{sectionTPM,
		func(p FingerprintPayload) any { return p.Optional.TPM },
		func(to *FingerprintPayload, from FingerprintPayload) { to.Optional.TPM = from.Optional.TPM }},
	{sectionMachineID,
		func(p FingerprintPayload) any {
			return struct {
				MachineID string `json:"machineId,omitempty"`
			}{p.Optional.MachineID}
		},
		func(to *FingerprintPayload, from FingerprintPayload) { to.Optional.MachineID = from.Optional.MachineID }},
}

// hardwareChange is a section that differs from the baseline.
type hardwareChange struct {
	section string
	detail  string // what differs, serial numbers and IDs shortened
}

// comparison is the result of a check.
type comparison struct {
	changes []hardwareChange
	// unread are the sections that are in the baseline but could not be read now.
	// They are neither equal nor different.
	unread []string
	// updated is the baseline with the sections that it did not have yet, nil without any.
	updated *FingerprintPayload
}

// compareFingerprints compares two normalized fingerprints section by section.
func compareFingerprints(baseline, live FingerprintPayload) (comparison, error) {
	var result comparison
	merged := baseline
	merged.Unreadable = nil
	filled := false
	for _, section := range fingerprintSections {
		missingBefore := slices.Contains(baseline.Unreadable, section.name) || appeared(section.name, baseline, live)
		missingNow := slices.Contains(live.Unreadable, section.name) ||
			(section.name == sectionMachineID && baseline.Optional.MachineID != "" && live.Optional.MachineID == "")
		switch {
		case missingNow && slices.Contains(baseline.Unreadable, section.name):
			merged.Unreadable = append(merged.Unreadable, section.name)
			continue
		case missingNow:
			result.unread = append(result.unread, section.name)
			continue
		case missingBefore:
			section.take(&merged, live)
			filled = true
			continue
		}
		detail, more, err := describeChange(section.value(baseline), section.value(live))
		if err != nil {
			return comparison{}, fmt.Errorf("compare %s: %w", section.name, err)
		}
		if detail == "" && more {
			section.take(&merged, live)
			filled = true
			continue
		}
		if section.name == sectionNICs && detail == "" {
			for _, nic := range brokenLinkLocks(baseline.PrimaryNICs, live.PrimaryNICs) {
				detail = joinDetail(detail, fmt.Sprintf("port %s (%s) has a link now and had none", nic.Name, nic.MAC))
			}
		}
		if detail != "" {
			result.changes = append(result.changes, hardwareChange{section: section.name, detail: detail})
		}
	}
	if filled {
		result.updated = &merged
	}
	return result, nil
}

// appeared reports whether a source of this section did not exist when the baseline was
// taken. A newer kernel or driver adds sources, and that is no other hardware. Plugged-in
// devices are not in here: a new one is a change.
func appeared(section string, baseline, live FingerprintPayload) bool {
	switch section {
	case sectionMemory:
		return len(baseline.Optional.MemoryModules) == 0 && len(live.Optional.MemoryModules) > 0
	case sectionPlatform:
		return platformValuesAppeared(baseline.PlatformDevices, live.PlatformDevices)
	case sectionRootDisk:
		return diskValuesAppeared(baseline.RootDisks, live.RootDisks)
	default:
		return false
	}
}

// platformValuesAppeared reports whether all values are still there, and new ones have a
// name that did not exist.
func platformValuesAppeared(before, now []PlatformDeviceIdentity) bool {
	for _, device := range before {
		if !slices.Contains(now, device) {
			return false
		}
	}
	more := false
	for _, device := range now {
		if slices.Contains(before, device) {
			continue
		}
		if slices.ContainsFunc(before, func(d PlatformDeviceIdentity) bool {
			return d.Type == device.Type && d.Name == device.Name
		}) {
			return false
		}
		more = true
	}
	return more
}

// diskValuesAppeared reports whether these are the same disks, and at least one has a serial
// or a WWN that it did not have.
func diskValuesAppeared(before, now []DiskIdentity) bool {
	if len(before) == 0 {
		return len(now) > 0
	}
	if len(before) != len(now) || slices.Equal(before, now) {
		return false
	}
	left := slices.Clone(now)
	matched := func(same func(before, now DiskIdentity) bool) func(DiskIdentity) bool {
		return func(disk DiskIdentity) bool {
			i := slices.IndexFunc(left, func(other DiskIdentity) bool { return same(disk, other) })
			if i < 0 {
				return false
			}
			left = slices.Delete(left, i, i+1)
			return true
		}
	}
	rest := slices.DeleteFunc(slices.Clone(before), matched(func(a, b DiskIdentity) bool { return a == b }))
	rest = slices.DeleteFunc(rest, matched(sameDiskWithMore))
	return len(rest) == 0
}

// sameDiskWithMore reports whether now has all that is known of a disk. A disk without any
// value but its name could be any other disk, so that one does not match.
func sameDiskWithMore(before, now DiskIdentity) bool {
	if before == (DiskIdentity{}) {
		return true
	}
	kept := func(before, now string) bool { return before == "" || before == now }
	return (before.Model != "" || before.Serial != "" || before.WWN != "") &&
		kept(before.Model, now.Model) && kept(before.Serial, now.Serial) && kept(before.WWN, now.WWN) &&
		(now.Serial != "" || now.WWN != "")
}

// nicIdentities returns what identifies the cards: the address, and the name only when the
// address is not unique, as on the ports of some switches. Names can change at a boot.
func nicIdentities(nics []NICIdentity) []NICIdentity {
	out := nicsWithoutLinkState(nics)
	keys := nicKeys(nics)
	for i := range out {
		if keys[i] == out[i].MAC {
			out[i].Name = ""
		}
	}
	return out
}

func nicsWithoutLinkState(nics []NICIdentity) []NICIdentity {
	out := slices.Clone(nics)
	for i := range out {
		out[i].LinkState = ""
	}
	return out
}

// describeChange returns what differs between two values of a section, or "". A value that
// the earlier one did not have at all is no difference, more reports that there is one.
func describeChange(before, after any) (detail string, more bool, err error) {
	beforeJSON, err := json.Marshal(before)
	if err != nil {
		return "", false, err
	}
	afterJSON, err := json.Marshal(after)
	if err != nil {
		return "", false, err
	}
	oldItems, oldIsList, err := decodeItems(beforeJSON)
	if err != nil {
		return "", false, err
	}
	newItems, newIsList, err := decodeItems(afterJSON)
	if err != nil {
		return "", false, err
	}
	if oldIsList || newIsList {
		for _, item := range missingItems(oldItems, newItems) {
			detail = joinDetail(detail, "removed: "+describeItem(item))
		}
		for _, item := range missingItems(newItems, oldItems) {
			detail = joinDetail(detail, "added: "+describeItem(item))
		}
		return detail, false, nil
	}

	previous, current := oldItems[0], newItems[0]
	for _, key := range sortedKeys(previous, current) {
		if _, known := previous[key]; !known {
			more = true
			continue
		}
		if fmt.Sprint(previous[key]) != fmt.Sprint(current[key]) {
			detail = joinDetail(detail, fmt.Sprintf("%s: %s -> %s", key, showValue(key, previous[key]), showValue(key, current[key])))
		}
	}
	return detail, more, nil
}

// decodeItems returns the objects of a list, or the only object of a section.
func decodeItems(data []byte) (items []map[string]any, isList bool, err error) {
	if string(data) == "null" {
		return nil, true, nil
	}
	if data[0] == '[' {
		err = json.Unmarshal(data, &items)
		return items, true, err
	}
	item := map[string]any{}
	err = json.Unmarshal(data, &item)
	return []map[string]any{item}, false, err
}

// missingItems returns the items of a that are not in b.
func missingItems(a, b []map[string]any) []map[string]any {
	known := make(map[string]int, len(b))
	for _, item := range b {
		known[itemKey(item)]++
	}
	missing := make([]map[string]any, 0)
	for _, item := range a {
		key := itemKey(item)
		if known[key] > 0 {
			known[key]--
			continue
		}
		missing = append(missing, item)
	}
	return missing
}

func itemKey(item map[string]any) string {
	return fmt.Sprintf("%#v", item) // fmt prints maps in key order
}

func describeItem(item map[string]any) string {
	parts := make([]string, 0, len(item))
	for _, key := range sortedKeys(item) {
		value := showValue(key, item[key])
		if key == "value" && item["name"] == "serial-number" {
			value = showValue("serial", item[key])
		}
		parts = append(parts, key+" "+value)
	}
	return strings.Join(parts, ", ")
}

// showValue quotes a value. Values that identify this one machine are shortened, because
// logs are passed on.
func showValue(key string, value any) string {
	if value == nil {
		return "none"
	}
	text := fmt.Sprint(value)
	switch key {
	case "uuid", "serial", "wwn", "machineId", "ekFingerprint":
		const shown = 4
		if len(text) > 2*shown {
			text = "..." + text[len(text)-shown:]
		} else {
			text = "..."
		}
	}
	return fmt.Sprintf("%q", text)
}

func sortedKeys(items ...map[string]any) []string {
	keys := make([]string, 0)
	for _, item := range items {
		for key := range item {
			if !slices.Contains(keys, key) {
				keys = append(keys, key)
			}
		}
	}
	slices.Sort(keys)
	return keys
}

func joinDetail(detail, more string) string {
	if detail == "" {
		return more
	}
	return detail + "; " + more
}
