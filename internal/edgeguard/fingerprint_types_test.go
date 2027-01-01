package edgeguard

import (
	"reflect"
	"strings"
	"testing"
)

func testFingerprint() FingerprintPayload {
	return normalizeFingerprintPayload(FingerprintPayload{
		System:      SystemIdentity{UUID: "4c4c4544-0042-4d10-8051-b4c04f4e3132", Serial: "ABCDEFGH1234"},
		CPU:         CPUIdentity{ModelName: "cpu", PhysicalCores: 4},
		PCIDevices:  []PCIDeviceIdentity{{Slot: "0000:00:0a.0", VendorID: "1AF4", DeviceID: "1059"}},
		RootDisks:   []DiskIdentity{{Serial: "disk-0001", Model: "disk"}},
		PrimaryNICs: []NICIdentity{{Name: "eth0", MAC: "AA:BB:CC:DD:EE:FF", LinkState: "1"}},
		USBDevices:  []USBDeviceIdentity{{BusPath: "1-1", VendorID: "05ac", ProductID: "8105", Serial: "usb-000111"}},
		Optional:    OptionalFingerprintSignals{MachineID: "0123456789abcdef0123456789abcdef"},
	})
}

func TestNormalizeIgnoresOrderAndCase(t *testing.T) {
	a := normalizeFingerprintPayload(FingerprintPayload{
		System:      SystemIdentity{UUID: "UUID-A "},
		PrimaryNICs: []NICIdentity{{Name: "eth1", MAC: "aa:bb:cc:dd:ee:ff"}, {Name: "eth0", MAC: "11:22:33:44:55:66"}},
		USBDevices:  []USBDeviceIdentity{{BusPath: "1-2"}, {BusPath: "1-1", VendorID: "05AC"}},
		RootDisks:   []DiskIdentity{{WWN: "NVME.2"}, {WWN: "nvme.1"}},
		Unreadable:  []string{"cpu", "bios", "cpu"},
	})
	b := normalizeFingerprintPayload(FingerprintPayload{
		System:      SystemIdentity{UUID: "uuid-a"},
		PrimaryNICs: []NICIdentity{{Name: "ETH0", MAC: "11:22:33:44:55:66"}, {Name: "ETH1", MAC: "AA:BB:CC:DD:EE:FF"}},
		USBDevices:  []USBDeviceIdentity{{BusPath: "1-1", VendorID: "05ac"}, {BusPath: "1-2"}},
		RootDisks:   []DiskIdentity{{WWN: "nvme.1"}, {WWN: "nvme.2"}},
		Unreadable:  []string{"bios", "cpu"},
	})
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("normalized fingerprints differ:\n%+v\n%+v", a, b)
	}
}

func TestCompareFingerprints(t *testing.T) {
	tests := []struct {
		name    string
		change  func(baseline, live *FingerprintPayload)
		changed map[string]string // section and a part of the detail
		unread  []string
		updated bool
	}{
		{name: "same", change: func(_, _ *FingerprintPayload) {}},
		{
			name:    "serial number is shortened",
			change:  func(_, l *FingerprintPayload) { l.System.Serial = "abcdefgh9999" },
			changed: map[string]string{sectionSystem: `serial: "...1234" -> "...9999"`},
		},
		{
			name:    "short serial number is hidden",
			change:  func(_, l *FingerprintPayload) { l.System.Serial = "secret" },
			changed: map[string]string{sectionSystem: `-> "..."`},
		},
		{
			name: "USB device exchanged",
			change: func(_, l *FingerprintPayload) {
				l.USBDevices = []USBDeviceIdentity{{BusPath: "1-1", VendorID: "0403", ProductID: "6001"}}
			},
			changed: map[string]string{sectionUSB: `removed: busPath "1-1", productId "8105", serial "...0111", vendorId "05ac"; added: busPath "1-1", productId "6001"`},
		},
		{
			name:    "all USB devices gone",
			change:  func(_, l *FingerprintPayload) { l.USBDevices = nil },
			changed: map[string]string{sectionUSB: "removed"},
		},
		{
			name: "disk and processor",
			change: func(_, l *FingerprintPayload) {
				l.RootDisks = []DiskIdentity{{Serial: "disk-0002", Model: "disk"}}
				l.CPU.PhysicalCores = 8
			},
			changed: map[string]string{sectionRootDisk: "added", sectionCPU: `physicalCores: "4" -> "8"`},
		},
		{
			name:   "cable unplugged",
			change: func(_, l *FingerprintPayload) { l.PrimaryNICs[0].LinkState = "0" },
		},
		{
			name:    "cable in a port that had none",
			change:  func(b, _ *FingerprintPayload) { b.PrimaryNICs[0].LinkState = "0" },
			changed: map[string]string{sectionNICs: "port eth0 (aa:bb:cc:dd:ee:ff) has a link now"},
		},
		{
			name: "a section that cannot be read is no change",
			change: func(_, l *FingerprintPayload) {
				l.USBDevices = nil
				l.Unreadable = []string{sectionUSB}
			},
			unread: []string{sectionUSB},
		},
		{
			name: "a section that was never read",
			change: func(b, l *FingerprintPayload) {
				b.USBDevices, l.USBDevices = nil, nil
				b.Unreadable, l.Unreadable = []string{sectionUSB}, []string{sectionUSB}
			},
		},
		{
			name: "a section that can be read now joins the baseline",
			change: func(b, _ *FingerprintPayload) {
				b.USBDevices = nil
				b.Unreadable = []string{sectionUSB}
			},
			updated: true,
		},
		{
			name:    "a machine ID that appears joins the baseline",
			change:  func(b, _ *FingerprintPayload) { b.Optional.MachineID = "" },
			updated: true,
		},
		{
			name:   "no machine ID at this boot",
			change: func(_, l *FingerprintPayload) { l.Optional.MachineID = "" },
			unread: []string{sectionMachineID},
		},
		{
			name:    "a value that only a newer kernel gives",
			change:  func(b, _ *FingerprintPayload) { b.System.Serial = "" },
			updated: true,
		},
		{
			name: "network cards swap their names",
			change: func(b, l *FingerprintPayload) {
				b.PrimaryNICs = []NICIdentity{{Name: "eth0", MAC: "01"}, {Name: "eth1", MAC: "02"}}
				l.PrimaryNICs = []NICIdentity{{Name: "eth1", MAC: "01"}, {Name: "eth0", MAC: "02"}}
			},
		},
		{
			name: "ports with the same address keep their names",
			change: func(b, l *FingerprintPayload) {
				b.PrimaryNICs = []NICIdentity{{Name: "lan0", MAC: "01"}, {Name: "lan1", MAC: "01"}}
				l.PrimaryNICs = []NICIdentity{{Name: "lan0", MAC: "01"}, {Name: "lan2", MAC: "01"}}
			},
			changed: map[string]string{sectionNICs: `removed: mac "01", name "lan1"; added: mac "01", name "lan2"`},
		},
		{
			name:    "a second USB device",
			change:  func(b, _ *FingerprintPayload) { b.USBDevices = nil },
			changed: map[string]string{sectionUSB: "added"},
		},
		{
			name:    "another machine ID",
			change:  func(_, l *FingerprintPayload) { l.Optional.MachineID = "ffffffffffffffffffffffffffffffff" },
			changed: map[string]string{sectionMachineID: `"...cdef" -> "...ffff"`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			baseline, live := testFingerprint(), testFingerprint()
			tt.change(&baseline, &live)
			got, err := compareFingerprints(baseline, live)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.changes) != len(tt.changed) || !reflect.DeepEqual(got.unread, tt.unread) {
				t.Fatalf("changes %+v, unread %v", got.changes, got.unread)
			}
			for _, change := range got.changes {
				if want, ok := tt.changed[change.section]; !ok || !strings.Contains(change.detail, want) {
					t.Errorf("%s: %q, want %q", change.section, change.detail, want)
				}
			}
			if (got.updated != nil) != tt.updated {
				t.Fatalf("updated = %+v", got.updated)
			}
			if tt.updated && !reflect.DeepEqual(*got.updated, testFingerprint()) {
				t.Fatalf("updated = %+v, want the live one", *got.updated)
			}
		})
	}
}

// Every field of the fingerprint has to belong to a section, or a change of it is missed.
func TestSectionsCoverTheFingerprint(t *testing.T) {
	full := FingerprintPayload{}
	fillStrings(reflect.ValueOf(&full).Elem())
	full.Unreadable = nil
	copied := FingerprintPayload{}
	for _, section := range fingerprintSections {
		section.take(&copied, full)
	}
	if !reflect.DeepEqual(full, copied) {
		t.Fatalf("sections miss a part:\n%+v\n%+v", full, copied)
	}
	// Without a value, the machine ID counts as not read, so it is one short.
	result, err := compareFingerprints(full, FingerprintPayload{})
	if err != nil || len(result.changes) != len(fingerprintSections)-1 || len(result.unread) != 1 {
		t.Fatalf("%d changes, unread %v, %v", len(result.changes), result.unread, err)
	}
}

func fillStrings(v reflect.Value) {
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			fillStrings(v.Field(i))
		}
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fillStrings(v.Index(0))
	case reflect.String:
		v.SetString("x")
	case reflect.Int, reflect.Int32:
		v.SetInt(7)
	case reflect.Bool:
		v.SetBool(true)
	}
}

func TestCompareFingerprints_ListsThatAppear(t *testing.T) {
	before, after := testFingerprint(), testFingerprint()
	before.RootDisks = nil
	after.Optional.MemoryModules = []MemoryModuleIdentity{{Serial: "1"}}
	after.PlatformDevices = []PlatformDeviceIdentity{{Name: "model"}}
	got, err := compareFingerprints(before, after)
	if err != nil || len(got.changes) != 0 || got.updated == nil || !reflect.DeepEqual(*got.updated, after) {
		t.Fatalf("%+v, %v, want them to join the baseline", got, err)
	}
	got, err = compareFingerprints(after, before)
	if err != nil || len(got.changes) != 3 {
		t.Fatalf("%+v, %v, want three changes", got, err)
	}
}

func TestCompareFingerprints_ValuesInListsThatAppear(t *testing.T) {
	type disks = []DiskIdentity
	type board = []PlatformDeviceIdentity
	tests := map[string]struct {
		disksBefore, disksNow disks
		boardBefore, boardNow board
		joins                 bool
	}{
		"disk serial": {disksBefore: disks{{Model: "m", DeviceID: "sda"}}, disksNow: disks{{Model: "m", Serial: "1"}}, joins: true},
		"disk WWN":    {disksBefore: disks{{Model: "m", Serial: "1"}}, disksNow: disks{{Model: "m", Serial: "1", WWN: "w"}}, joins: true},
		"one of two disks": {
			disksBefore: disks{{Model: "m", DeviceID: "sda"}, {Model: "m", Serial: "1"}},
			disksNow:    disks{{Model: "m", Serial: "1"}, {Model: "m", Serial: "2"}},
			joins:       true,
		},
		"disk without any value": {disksBefore: disks{{}}, disksNow: disks{{Serial: "1"}}, joins: true},
		"other model":            {disksBefore: disks{{Model: "m", DeviceID: "sda"}}, disksNow: disks{{Model: "n", Serial: "1"}}},
		"other serial":           {disksBefore: disks{{Model: "m", Serial: "1"}}, disksNow: disks{{Model: "m", Serial: "2", WWN: "w"}}},
		"only a name before":     {disksBefore: disks{{DeviceID: "vda"}}, disksNow: disks{{Serial: "1"}}},
		"one more disk":          {disksBefore: disks{{Serial: "1"}}, disksNow: disks{{Serial: "1"}, {Serial: "2"}}},
		"board serial": {
			boardBefore: board{{Name: "model", Value: "a"}},
			boardNow:    board{{Name: "model", Value: "a"}, {Name: "serial-number", Value: "1"}},
			joins:       true,
		},
		"other board": {
			boardBefore: board{{Name: "model", Value: "a"}},
			boardNow:    board{{Name: "model", Value: "b"}, {Name: "serial-number", Value: "1"}},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			before := FingerprintPayload{RootDisks: tt.disksBefore, PlatformDevices: tt.boardBefore}
			now := FingerprintPayload{RootDisks: tt.disksNow, PlatformDevices: tt.boardNow}
			got, err := compareFingerprints(before, now)
			if err != nil {
				t.Fatal(err)
			}
			if joins := got.updated != nil && len(got.changes) == 0; joins != tt.joins {
				t.Fatalf("%+v, want joins = %v", got, tt.joins)
			}
			if !tt.joins && len(got.changes) != 1 {
				t.Fatalf("%+v, want a change", got)
			}
		})
	}
}

func TestCompareFingerprints_SteppingZeroIsAValue(t *testing.T) {
	before, after := testFingerprint(), testFingerprint()
	after.CPU.Stepping = 7
	got, err := compareFingerprints(before, after)
	if err != nil || len(got.changes) != 1 {
		t.Fatalf("%+v, %v, want a change", got, err)
	}
}

func TestCompareFingerprints_RAIDSerialAppears(t *testing.T) {
	before, after := testFingerprint(), testFingerprint()
	before.RootDisks = []DiskIdentity{{Model: raidModel, DeviceID: "md0"}}
	after.RootDisks = []DiskIdentity{{Model: raidModel, Serial: "3aaa0122"}}
	got, err := compareFingerprints(before, after)
	if err != nil || len(got.changes) != 0 || got.updated == nil {
		t.Fatalf("%+v, %v, want it to join the baseline", got, err)
	}
	got, err = compareFingerprints(after, before)
	if err != nil || len(got.changes) != 1 {
		t.Fatalf("%+v, %v, want a change", got, err)
	}
}
