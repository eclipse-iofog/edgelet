package edgeguard

import (
	"os"
	"strings"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/config"
)

func vmPayload() FingerprintPayload {
	return FingerprintPayload{
		SchemaVersion: 1,
		System:        SystemIdentity{UUID: "20419b50-f7ff-4fa9-841e-9b8079a8780a", Manufacturer: "QEMU"},
		CPU:           CPUIdentity{Vendor: "GenuineIntel", ModelName: "Intel Xeon", Family: "6", Model: "85", PhysicalCores: 1},
		PCIDevices: []PCIDeviceIdentity{
			{Slot: "0000:00:00.0", Class: "0x060000", VendorID: "0x8086", DeviceID: "0x29c0"},
			{Slot: "0000:00:02.4", Class: "0x060400", VendorID: "0x1b36", DeviceID: "0x000c"},
			{Slot: "0000:05:00.0", Class: "0x020000", VendorID: "0x1af4", DeviceID: "0x1041"},
		},
		RootDisk:    DiskIdentity{DeviceID: "/dev/sda2", Model: "QEMU HARDDISK"},
		PrimaryNICs: []NICIdentity{{Name: "enp5s0", MAC: "10:66:6a:8a:2f:e7", LinkState: "1"}},
	}
}

func identity(t *testing.T, p FingerprintPayload) string {
	t.Helper()
	c, err := canonicalizeIdentityFingerprint(p)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// A NIC hot-plugged into a running VM lands in a reserved slot; the next cold
// boot gives it a root port of its own (measured on an Incus VM). That must not
// read as a hardware change -- the NIC itself still does.
func TestHotPlugThenColdBootIsTheSameHardware(t *testing.T) {
	hotPlugged := vmPayload()
	hotPlugged.PCIDevices = append(hotPlugged.PCIDevices,
		PCIDeviceIdentity{Slot: "0000:06:00.0", Class: "0x020000", VendorID: "0x1af4", DeviceID: "0x1041"})
	coldBoot := vmPayload()
	coldBoot.PCIDevices = append(coldBoot.PCIDevices,
		PCIDeviceIdentity{Slot: "0000:00:02.5", Class: "0x060400", VendorID: "0x1b36", DeviceID: "0x000c"},
		PCIDeviceIdentity{Slot: "0000:06:00.0", Class: "0x020000", VendorID: "0x1af4", DeviceID: "0x1041"})
	if identity(t, hotPlugged) != identity(t, coldBoot) {
		t.Fatal("a root port added by a cold boot must not change the identity")
	}
	if identity(t, vmPayload()) == identity(t, hotPlugged) {
		t.Fatal("a NIC added must still change the identity")
	}
}

// Resizing a virtual node changes the core count with the same processor.
func TestCoreCountIsNotIdentityTheProcessorIs(t *testing.T) {
	resized := vmPayload()
	resized.CPU.PhysicalCores = 2
	if identity(t, vmPayload()) != identity(t, resized) {
		t.Fatal("a second vCPU must not change the identity")
	}
	other := vmPayload()
	other.CPU.ModelName = "AMD EPYC"
	if identity(t, vmPayload()) == identity(t, other) {
		t.Fatal("another processor must change the identity")
	}
}

func TestIdentityLeavesThePayloadAsCollected(t *testing.T) {
	p := vmPayload()
	_ = identity(t, p)
	if len(p.PCIDevices) != 3 || p.PrimaryNICs[0].LinkState != "1" || p.CPU.PhysicalCores != 1 {
		t.Fatalf("the collected payload was modified: %+v", p)
	}
}

// A baseline in upstream's identity form migrates on the same hardware; on
// other hardware it is still a change.
func TestUpstreamBaselineMigratesOnlyOnTheSameHardware(t *testing.T) {
	m := &Manager{}
	p := vmPayload()
	upstream, err := canonicalizeUpstreamIdentityFingerprint(p)
	if err != nil {
		t.Fatal(err)
	}
	if upstream == identity(t, p) {
		t.Fatal("upstream's form and the lab's must differ here, or migration could not be told apart")
	}
	if !m.matchesUpstreamIdentity(m.hashData(upstream), p) {
		t.Fatal("upstream's hash of the same hardware must migrate")
	}
	other := vmPayload()
	other.RootDisk.Serial = "new-disk"
	if m.matchesUpstreamIdentity(m.hashData(upstream), other) {
		t.Fatal("upstream's hash of other hardware must not migrate")
	}
}

func TestDiffNamesWhatChangedAndNotWhatIsIgnored(t *testing.T) {
	before := vmPayload()
	after := vmPayload()
	after.PrimaryNICs[0].LinkState = "0"
	after.CPU.PhysicalCores = 4
	after.PCIDevices = append(after.PCIDevices, PCIDeviceIdentity{Slot: "0000:00:02.5", Class: "0x060400"})
	if d := fingerprintDiff(before, after); len(d) != 0 {
		t.Fatalf("ignored fields reported: %v", d)
	}
	after.RootDisk.Serial = "new-disk"
	d := fingerprintDiff(before, after)
	if len(d) != 1 || !strings.HasPrefix(d[0], "rootDisk: ") || !strings.Contains(d[0], "new-disk") {
		t.Fatalf("diff: %v", d)
	}
}

// The baseline payload is kept on disk, so the first check after a boot can
// still name what changed; it is not rewritten at every attestation.
func TestBaselinePayloadKeptOnDisk(t *testing.T) {
	m := &Manager{config: &config.Config{DiskDirectory: t.TempDir()}}
	if _, ok := m.baselinePayload(); ok {
		t.Fatal("nothing kept yet")
	}
	m.keepBaselinePayload(vmPayload(), true)
	changed := vmPayload()
	changed.RootDisk.Serial = "new-disk"
	m.keepBaselinePayload(changed, false)
	kept, ok := m.baselinePayload()
	if !ok || kept.RootDisk.Serial != "" {
		t.Fatalf("kept %+v %v: write=false must not replace a kept baseline", kept.RootDisk, ok)
	}
	if fi, err := os.Stat(m.baselinePath()); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("baseline file: %v %v", fi, err)
	}
}
