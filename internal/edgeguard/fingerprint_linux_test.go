package edgeguard

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

// fakeSystem is a copy of the kernel's file layout in a temporary directory.
type fakeSystem struct {
	t    *testing.T
	root string
	macs map[string]string
	devs map[string]string
}

func newFakeSystem(t *testing.T) *fakeSystem {
	return &fakeSystem{t: t, root: t.TempDir(), macs: map[string]string{}, devs: map[string]string{}}
}

func (s *fakeSystem) write(path, content string) {
	s.t.Helper()
	full := filepath.Join(s.root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		s.t.Fatal(err)
	}
}

func (s *fakeSystem) link(path, target string) {
	s.t.Helper()
	full := filepath.Join(s.root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		s.t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(s.root, target), 0o755); err != nil {
		s.t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(s.root, target), full); err != nil {
		s.t.Fatal(err)
	}
}

func (s *fakeSystem) read() FingerprintPayload {
	r := linuxReader{
		root:         s.root,
		permanentMAC: func(name string) string { return s.macs[name] },
		blockDevice:  func(path string) (string, error) { return s.devs[path], nil },
	}
	return r.collect()
}

func (s *fakeSystem) mountRoot(number, source string) {
	s.write("proc/self/mountinfo", "1 1 0:2 / / rw - rootfs rootfs rw\n"+
		"22 1 "+number+" / / rw,relatime shared:1 - ext4 "+source+" rw\n"+
		"23 22 0:21 / /proc rw - proc proc rw\n")
}

func TestLinuxRootDisk(t *testing.T) {
	const nvme = "sys/devices/pci0000:00/nvme/nvme0/nvme0n1"
	addNVMe := func(s *fakeSystem) {
		s.write(nvme+"/wwid", "eui.0025385b71b0a1c2\n")
		s.write(nvme+"/device/serial", "S4EVNX0N123456      \n")
		s.write(nvme+"/device/model", "Samsung SSD 970\n")
		s.write(nvme+"/nvme0n1p2/partition", "2\n")
	}
	nvmeDisk := DiskIdentity{Serial: "S4EVNX0N123456", WWN: "eui.0025385b71b0a1c2", Model: "Samsung SSD 970"}

	tests := []struct {
		name  string
		setup func(s *fakeSystem)
		want  []DiskIdentity
	}{
		{
			name: "NVMe partition",
			setup: func(s *fakeSystem) {
				addNVMe(s)
				s.mountRoot("259:2", "/dev/nvme0n1p2")
				s.link("sys/dev/block/259:2", nvme+"/nvme0n1p2")
			},
			want: []DiskIdentity{nvmeDisk},
		},
		{
			name: "encrypted LVM",
			setup: func(s *fakeSystem) {
				addNVMe(s)
				s.mountRoot("253:1", "/dev/mapper/vg0-root")
				s.link("sys/dev/block/253:1", "sys/devices/virtual/block/dm-1")
				s.link("sys/devices/virtual/block/dm-1/slaves/dm-0", "sys/devices/virtual/block/dm-0")
				s.link("sys/devices/virtual/block/dm-0/slaves/nvme0n1p2", nvme+"/nvme0n1p2")
			},
			want: []DiskIdentity{nvmeDisk},
		},
		{
			name: "eMMC",
			setup: func(s *fakeSystem) {
				const mmc = "sys/devices/platform/mmc0/block/mmcblk0"
				s.write(mmc+"/device/cid", "1501004247344233520123456789ab00\n")
				s.write(mmc+"/device/serial", "0x01234567\n")
				s.write(mmc+"/device/name", "BGND3R\n")
				s.write(mmc+"/mmcblk0p2/partition", "2\n")
				s.mountRoot("179:2", "/dev/mmcblk0p2")
				s.link("sys/dev/block/179:2", mmc+"/mmcblk0p2")
			},
			want: []DiskIdentity{{Serial: "0x01234567", WWN: "1501004247344233520123456789ab00", Model: "BGND3R"}},
		},
		{
			name: "SATA disk with another name after a boot",
			setup: func(s *fakeSystem) {
				const sdb = "sys/devices/pci0000:00/ata1/block/sdb"
				s.write(sdb+"/device/vpd_pg80", "\x00\x80\x00\x08  WD1234extra")
				s.write(sdb+"/device/model", "WDC\n")
				s.write(sdb+"/sdb1/partition", "1\n")
				s.mountRoot("8:17", "/dev/sdb1")
				s.link("sys/dev/block/8:17", sdb+"/sdb1")
			},
			want: []DiskIdentity{{Serial: "WD1234", Model: "WDC"}},
		},
		{
			name: "virtual disk without a serial number",
			setup: func(s *fakeSystem) {
				s.write("sys/devices/virtio0/block/vda/size", "100\n")
				s.mountRoot("254:0", "/dev/vda")
				s.link("sys/dev/block/254:0", "sys/devices/virtio0/block/vda")
			},
			want: []DiskIdentity{{DeviceID: "vda"}},
		},
		{
			name: "software RAID",
			setup: func(s *fakeSystem) {
				addNVMe(s)
				s.write("sys/devices/virtual/block/md0/md/uuid", "3aaa0122-29827cfa-5331ad66-ca767371\n")
				s.link("sys/devices/virtual/block/md0/slaves/nvme0n1p2", nvme+"/nvme0n1p2")
				s.mountRoot("9:0", "/dev/md0")
				s.link("sys/dev/block/9:0", "sys/devices/virtual/block/md0")
			},
			want: []DiskIdentity{{Serial: "3aaa0122-29827cfa-5331ad66-ca767371", Model: "raid"}},
		},
		{
			name: "btrfs",
			setup: func(s *fakeSystem) {
				addNVMe(s)
				s.mountRoot("0:30", "/dev/nvme0n1p2")
				s.devs["/dev/nvme0n1p2"] = "259:2"
				s.link("sys/dev/block/259:2", nvme+"/nvme0n1p2")
			},
			want: []DiskIdentity{nvmeDisk},
		},
		{
			name:  "container file system",
			setup: func(s *fakeSystem) { s.mountRoot("0:55", "overlay") },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newFakeSystem(t)
			tt.setup(s)
			got := s.read()
			if !slices.Equal(got.RootDisks, tt.want) || len(got.Unreadable) != 0 {
				t.Fatalf("disks %+v, unreadable %v, want %+v", got.RootDisks, got.Unreadable, tt.want)
			}
		})
	}
}

func TestLinuxNICs(t *testing.T) {
	s := newFakeSystem(t)
	card := func(name, address string) string {
		device := "sys/devices/pci0000:00/" + name
		s.write(netClassDir+"/"+name+"/address", address+"\n")
		s.write(netClassDir+"/"+name+"/addr_assign_type", "0\n")
		s.write(netClassDir+"/"+name+"/carrier", "1\n")
		s.link(netClassDir+"/"+name+"/device", device)
		return device
	}
	virtual := func(name string) {
		s.write(netClassDir+"/"+name+"/address", "02:00:00:00:00:01\n")
		s.write(netClassDir+"/"+name+"/carrier", "1\n")
	}
	wifi := func(name, address string) {
		s.write(netClassDir+"/"+name+"/address", address+"\n")
		s.link(netClassDir+"/"+name+"/device", "sys/devices/wifi")
		s.link(netClassDir+"/"+name+"/phy80211", "sys/class/ieee80211/phy0")
	}

	card("enp1s0", "aa:00:00:00:00:01")
	card("lan0", "aa:00:00:00:00:02") // the name does not tell what a card is
	card("bonded", "aa:00:00:00:00:01")
	s.macs["bonded"] = "aa:00:00:00:00:03"
	card("random", "fa:12:34:56:78:9a")
	s.write(netClassDir+"/random/addr_assign_type", "1\n")
	card("set", "fa:12:34:56:78:9b") // a random card, as a member of a bond
	s.write(netClassDir+"/set/addr_assign_type", "3\n")
	s.link(card("ens3v0", "aa:00:00:00:00:04")+"/physfn", "sys/devices/pci0000:00/ens3")
	card("wwp0s20u4", "aa:00:00:00:00:05")
	s.write(netClassDir+"/wwp0s20u4/uevent", "DEVTYPE=wwan\nINTERFACE=wwp0s20u4\n")
	for _, name := range []string{"lo", "enp1s0.100", "docker0", "veth12", "eth0.20"} {
		virtual(name)
	}
	s.write("sys/class/ieee80211/phy0/macaddress", "bb:00:00:00:00:01\n")
	wifi("wlo1", "de:ad:be:ef:00:01") // a random address during a scan
	wifi("p2p-dev-wlo1", "bb:00:00:00:00:01")

	want := []NICIdentity{
		{Name: "bonded", MAC: "aa:00:00:00:00:03", LinkState: "1"},
		{Name: "enp1s0", MAC: "aa:00:00:00:00:01", LinkState: "1"},
		{Name: "lan0", MAC: "aa:00:00:00:00:02", LinkState: "1"},
		{Name: "random", MAC: "random", LinkState: "1"},
		{Name: "set", MAC: "random", LinkState: "1"},
		{Name: "wifi", MAC: "bb:00:00:00:00:01", LinkState: linkWireless},
	}
	got := s.read()
	slices.SortFunc(got.PrimaryNICs, func(a, b NICIdentity) int { return slices.Compare([]byte(a.Name), []byte(b.Name)) })
	if !reflect.DeepEqual(got.PrimaryNICs, want) || len(got.Unreadable) != 0 {
		t.Fatalf("NICs %+v\nunreadable %v\nwant %+v", got.PrimaryNICs, got.Unreadable, want)
	}
}

func TestLinuxBoardAndMachineID(t *testing.T) {
	s := newFakeSystem(t)
	s.write(deviceTreeDir+"/model", "Raspberry Pi 4 Model B Rev 1.4\x00")
	s.write(deviceTreeDir+"/compatible", "raspberrypi,4-model-b\x00brcm,bcm2711\x00")
	s.write(deviceTreeDir+"/serial-number", "10000000abcdef01\x00")
	s.write("etc/machine-id", "0123456789abcdef0123456789abcdef\n")
	s.write(dmiDir+"/product_serial", "Not Specified\n")

	got := s.read()
	want := []PlatformDeviceIdentity{
		{Type: "devicetree", Name: "model", Value: "Raspberry Pi 4 Model B Rev 1.4"},
		{Type: "devicetree", Name: "compatible", Value: "raspberrypi,4-model-b,brcm,bcm2711"},
		{Type: "devicetree", Name: "serial-number", Value: "10000000abcdef01"},
	}
	if !slices.Equal(got.PlatformDevices, want) {
		t.Fatalf("platform devices %+v", got.PlatformDevices)
	}
	if got.Optional.MachineID != "0123456789abcdef0123456789abcdef" || got.System.Serial != "" {
		t.Fatalf("machine ID %q, serial %q", got.Optional.MachineID, got.System.Serial)
	}

	s.write("sys/devices/system/cpu/present", "0-3\n")
	if got := s.read().CPU.Processors; got != "0-3" {
		t.Fatalf("processors %q", got)
	}

	s.write("run/machine-id", "ffffffffffffffffffffffffffffffff\n")
	if got := s.read().Optional.MachineID; got != "" {
		t.Fatalf("machine ID %q, want none for an ID that lasts one boot only", got)
	}
}

func TestLinuxPCISkipsVirtualFunctions(t *testing.T) {
	s := newFakeSystem(t)
	for _, slot := range []string{"0000:01:00.0", "0000:01:10.0"} {
		s.write("sys/bus/pci/devices/"+slot+"/vendor", "0x8086\n")
	}
	s.link("sys/bus/pci/devices/0000:01:10.0/physfn", "sys/devices/pci0000:00/0000:01:00.0")
	got := s.read().PCIDevices
	if len(got) != 1 || got[0].Slot != "0000:01:00.0" {
		t.Fatalf("PCI devices %+v", got)
	}
}

// A value that is there but cannot be read must not look like a missing one.
func TestLinuxReadErrorIsNotAnEmptyValue(t *testing.T) {
	s := newFakeSystem(t)
	// A directory in place of the file: reading it gives an error for root too.
	if err := os.MkdirAll(filepath.Join(s.root, dmiDir, "board_serial"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := s.read().Unreadable; !slices.Contains(got, sectionBoard) || slices.Contains(got, sectionSystem) {
		t.Fatalf("unreadable %v, want only %s", got, sectionBoard)
	}
}

func TestLinuxRealSystemIsStable(t *testing.T) {
	first, second := collectFingerprint(t.Context()), collectFingerprint(t.Context())
	first.PrimaryNICs, second.PrimaryNICs = nicsWithoutLinkState(first.PrimaryNICs), nicsWithoutLinkState(second.PrimaryNICs)
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("two readings differ:\n%+v\n%+v", first, second)
	}
	t.Logf("%+v", first)
}
