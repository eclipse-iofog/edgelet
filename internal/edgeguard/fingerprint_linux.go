//go:build linux

package edgeguard

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

const (
	dmiDir        = "sys/class/dmi/id"
	deviceTreeDir = "sys/firmware/devicetree/base"
	netClassDir   = "sys/class/net"
	blockDevDir   = "sys/dev/block"
	tpmDir        = "sys/class/tpm/tpm0"
)

// linuxReader reads the hardware identity from the files of the kernel. Paths are
// relative to root.
type linuxReader struct {
	root string
	// permanentMAC returns the address that is built into a network card, or "".
	permanentMAC func(name string) string
	// blockDevice returns the number of a block device, such as /dev/sda1, as "8:1".
	blockDevice func(path string) (string, error)
	payload     *FingerprintPayload
}

func collectPlatformFingerprint(_ context.Context) FingerprintPayload {
	r := linuxReader{root: "/", permanentMAC: permanentMAC, blockDevice: blockDeviceNumber}
	return r.collect()
}

func (r *linuxReader) collect() FingerprintPayload {
	payload := FingerprintPayload{}
	r.payload = &payload

	payload.System = SystemIdentity{
		UUID:         r.readDMI(sectionSystem, "product_uuid"),
		Serial:       r.readDMI(sectionSystem, "product_serial"),
		Manufacturer: r.readDMI(sectionSystem, "sys_vendor"),
		Model:        r.readDMI(sectionSystem, "product_name"),
	}
	payload.BIOS = BIOSIdentity{
		Manufacturer: r.readDMI(sectionBIOS, "bios_vendor"),
		Version:      r.readDMI(sectionBIOS, "bios_version"),
	}
	payload.Motherboard = MotherboardIdentity{
		Product: r.readDMI(sectionBoard, "board_name"),
		Serial:  r.readDMI(sectionBoard, "board_serial"),
	}
	payload.CPU.Processors = r.read(sectionCPU, "sys/devices/system/cpu/present")
	payload.PCIDevices = r.pciDevices()
	payload.RootDisks = r.rootDisks()
	payload.PrimaryNICs = r.nics()
	payload.USBDevices = r.usbDevices()
	payload.PlatformDevices = r.platformDevices()
	payload.Optional = OptionalFingerprintSignals{
		MemoryModules: r.memoryModules(),
		Firmware:      FirmwareIdentity{SecureBootState: r.secureBootState()},
		TPM:           r.tpm(),
		MachineID:     r.machineID(),
	}
	return payload
}

func (r *linuxReader) path(elem ...string) string {
	return filepath.Join(append([]string{r.root}, elem...)...)
}

// readBytes reads a file. A file that is not there, or that the device does not support,
// gives no data. Any other error marks the section as unreadable.
func (r *linuxReader) readBytes(section string, elem ...string) []byte {
	data, err := os.ReadFile(r.path(elem...))
	if err != nil {
		if !isAbsent(err) {
			r.payload.noteUnreadable(section, err)
		}
		return nil
	}
	return data
}

func (r *linuxReader) read(section string, elem ...string) string {
	return strings.TrimSpace(string(r.readBytes(section, elem...)))
}

func (r *linuxReader) readDir(section string, elem ...string) []string {
	entries, err := os.ReadDir(r.path(elem...))
	if err != nil {
		if !isAbsent(err) {
			r.payload.noteUnreadable(section, err)
		}
		return nil
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func (r *linuxReader) exists(elem ...string) bool {
	_, err := os.Stat(r.path(elem...))
	return err == nil
}

func isAbsent(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.EINVAL) ||
		errors.Is(err, unix.ENXIO) || errors.Is(err, unix.ENODATA) || errors.Is(err, unix.EOPNOTSUPP)
}

func (r *linuxReader) readDMI(section, name string) string {
	value := r.read(section, dmiDir, name)
	switch strings.ToLower(value) {
	case "none", "not specified", "not available", "unknown", "to be filled by o.e.m.":
		return ""
	default:
		return value
	}
}

func (r *linuxReader) pciDevices() []PCIDeviceIdentity {
	const dir = "sys/bus/pci/devices"
	names := r.readDir(sectionPCI, dir)
	devices := make([]PCIDeviceIdentity, 0, len(names))
	for _, name := range names {
		if r.exists(dir, name, "physfn") {
			continue // a virtual function, made by software
		}
		dev := PCIDeviceIdentity{
			Slot:            name,
			Class:           r.read(sectionPCI, dir, name, "class"),
			VendorID:        r.read(sectionPCI, dir, name, "vendor"),
			DeviceID:        r.read(sectionPCI, dir, name, "device"),
			SubsystemVendor: r.read(sectionPCI, dir, name, "subsystem_vendor"),
			SubsystemDevice: r.read(sectionPCI, dir, name, "subsystem_device"),
		}
		if dev.Class == "" && dev.VendorID == "" && dev.DeviceID == "" {
			continue
		}
		devices = append(devices, dev)
	}
	return devices
}

// rootDisks returns the disks that hold the root file system. It follows partitions, LVM
// and encryption down to the disks. A software RAID counts as one disk, so that the
// failure or exchange of a member is not another root disk.
func (r *linuxReader) rootDisks() []DiskIdentity {
	number := r.rootDeviceNumber()
	if number == "" {
		return nil
	}
	dir, err := filepath.EvalSymlinks(r.path(blockDevDir, number))
	if err != nil {
		if !isAbsent(err) {
			r.payload.noteUnreadable(sectionRootDisk, err)
		}
		return nil
	}
	return r.disksBelow(dir, 0)
}

// rootDeviceNumber returns the "major:minor" of the block device of the root file system.
func (r *linuxReader) rootDeviceNumber() string {
	number, source := "", ""
	for _, line := range strings.Split(r.read(sectionRootDisk, "proc/self/mountinfo"), "\n") {
		// ID, parent, major:minor, root, mount point, options, ..., "-", type, source, options
		mount, origin, ok := strings.Cut(line, " - ")
		mountFields, originFields := strings.Fields(mount), strings.Fields(origin)
		if !ok || len(mountFields) < 5 || len(originFields) < 2 || mountFields[4] != "/" {
			continue
		}
		// A later mount hides an earlier one.
		number, source = mountFields[2], originFields[1]
	}
	if !strings.HasPrefix(number, "0:") {
		return number
	}
	// btrfs has no device number of its own, but names its device.
	if !strings.HasPrefix(source, "/dev/") {
		return ""
	}
	number, err := r.blockDevice(source)
	if err != nil && !isAbsent(err) {
		r.payload.noteUnreadable(sectionRootDisk, err)
	}
	return number
}

func (r *linuxReader) disksBelow(dir string, depth int) []DiskIdentity {
	const maxDepth = 8
	rel, err := filepath.Rel(r.path(), dir)
	if err != nil || depth > maxDepth {
		return nil
	}
	if r.exists(rel, "partition") {
		return r.disksBelow(filepath.Dir(dir), depth+1)
	}
	if r.exists(rel, "md") {
		disk := DiskIdentity{Model: raidModel, Serial: r.read(sectionRootDisk, rel, "md/uuid")}
		if disk.Serial == "" {
			disk.DeviceID = filepath.Base(rel)
		}
		return []DiskIdentity{disk}
	}
	if slaves := r.readDir(sectionRootDisk, rel, "slaves"); len(slaves) > 0 {
		disks := make([]DiskIdentity, 0, len(slaves))
		for _, slave := range slaves {
			slaveDir, err := filepath.EvalSymlinks(r.path(rel, "slaves", slave))
			if err != nil {
				r.payload.noteUnreadable(sectionRootDisk, err)
				continue
			}
			for _, disk := range r.disksBelow(slaveDir, depth+1) {
				if !slices.Contains(disks, disk) {
					disks = append(disks, disk)
				}
			}
		}
		return disks
	}

	disk := DiskIdentity{
		Serial: r.firstValue(sectionRootDisk, rel, "device/serial", "serial"),
		WWN:    r.firstValue(sectionRootDisk, rel, "wwid", "device/wwid", "device/cid"),
		Model:  r.firstValue(sectionRootDisk, rel, "device/model", "device/name"),
	}
	if disk.Serial == "" {
		disk.Serial = vpdSerial(r.readBytes(sectionRootDisk, rel, "device/vpd_pg80"))
	}
	if disk.Serial == "" && disk.WWN == "" {
		// The name can change with the order of the disks at boot, so it is the last choice.
		disk.DeviceID = filepath.Base(rel)
	}
	return []DiskIdentity{disk}
}

func (r *linuxReader) firstValue(section, dir string, files ...string) string {
	for _, file := range files {
		if value := r.read(section, dir, file); value != "" {
			return value
		}
	}
	return ""
}

// vpdSerial returns the serial number in the SCSI page 0x80: a header of four bytes, the
// last two of them the length, and then the text.
func vpdSerial(page []byte) string {
	const header = 4
	if len(page) <= header {
		return ""
	}
	text := page[header:]
	if length := int(page[2])<<8 | int(page[3]); length < len(text) {
		text = text[:length]
	}
	return strings.Trim(string(text), " \t\r\n\x00")
}

// nics returns the network cards. An interface without a device, such as a VLAN, a bridge
// or a container interface, is made by software, and so is a virtual function.
func (r *linuxReader) nics() []NICIdentity {
	nics := make([]NICIdentity, 0)
	for _, name := range r.readDir(sectionNICs, netClassDir) {
		if !r.exists(netClassDir, name, "device") || r.exists(netClassDir, name, "device/physfn") {
			continue
		}
		if r.exists(netClassDir, name, "phy80211") {
			// Scans use random addresses, and hotspots add interfaces. The radio stays.
			mac := r.read(sectionNICs, netClassDir, name, "phy80211/macaddress")
			if mac == "" || isZeroMAC(mac) {
				continue
			}
			nic := NICIdentity{Name: "wifi", MAC: mac, LinkState: linkWireless}
			if !slices.Contains(nics, nic) {
				nics = append(nics, nic)
			}
			continue
		}
		if strings.Contains(r.read(sectionNICs, netClassDir, name, "uevent"), "DEVTYPE=wwan") {
			// The address of a cellular interface belongs to the session. The modem is a USB
			// or PCI device and is checked there.
			continue
		}
		mac := r.cardMAC(name)
		if mac == "" {
			continue
		}
		nics = append(nics, NICIdentity{Name: name, MAC: mac, LinkState: r.carrier(name)})
	}
	return nics
}

// cardMAC returns the built-in address of a wired card, because software can change the
// current one.
func (r *linuxReader) cardMAC(name string) string {
	const addressIsBuiltIn = "0"
	if mac := r.permanentMAC(name); mac != "" && !isZeroMAC(mac) {
		return mac
	}
	mac := r.read(sectionNICs, netClassDir, name, "address")
	if mac == "" || isZeroMAC(mac) {
		return ""
	}
	// Without a built-in address, the card got a random one, or one that software has set.
	if kind := r.read(sectionNICs, netClassDir, name, "addr_assign_type"); kind != "" && kind != addressIsBuiltIn {
		return randomMAC
	}
	return mac
}

func isZeroMAC(mac string) bool {
	return strings.Trim(mac, "0:") == ""
}

// carrier returns 1 or 0, or unknown for an interface that is administratively down.
func (r *linuxReader) carrier(name string) string {
	data, err := os.ReadFile(r.path(netClassDir, name, "carrier"))
	if err != nil {
		return linkUnknown
	}
	return normalizeLinkState(string(data))
}

func (r *linuxReader) usbDevices() []USBDeviceIdentity {
	const (
		dir      = "sys/bus/usb/devices"
		hubClass = "09"
	)
	names := r.readDir(sectionUSB, dir)
	devices := make([]USBDeviceIdentity, 0, len(names))
	for _, name := range names {
		if strings.HasPrefix(name, "usb") {
			continue
		}
		vendorID := r.read(sectionUSB, dir, name, "idVendor")
		productID := r.read(sectionUSB, dir, name, "idProduct")
		if vendorID == "" || productID == "" {
			continue
		}
		if r.read(sectionUSB, dir, name, "bDeviceClass") == hubClass {
			continue
		}
		devices = append(devices, USBDeviceIdentity{
			BusPath:      name,
			VendorID:     vendorID,
			ProductID:    productID,
			Manufacturer: r.read(sectionUSB, dir, name, "manufacturer"),
			Product:      r.read(sectionUSB, dir, name, "product"),
			Serial:       r.read(sectionUSB, dir, name, "serial"),
		})
	}
	return devices
}

// platformDevices returns the board identity of systems with a device tree, such as most
// Arm boards.
func (r *linuxReader) platformDevices() []PlatformDeviceIdentity {
	devices := make([]PlatformDeviceIdentity, 0)
	for _, name := range []string{"model", "compatible", "serial-number"} {
		// Strings in the device tree end with a zero byte, a list has one after each string.
		raw := strings.Trim(string(r.readBytes(sectionPlatform, deviceTreeDir, name)), "\x00 \n")
		value := strings.ReplaceAll(raw, "\x00", ",")
		if value != "" {
			devices = append(devices, PlatformDeviceIdentity{Type: "devicetree", Name: name, Value: value})
		}
	}
	return devices
}

func (r *linuxReader) memoryModules() []MemoryModuleIdentity {
	const dir = "sys/devices/system/edac/mc"
	modules := make([]MemoryModuleIdentity, 0)
	for _, mc := range r.readDir(sectionMemory, dir) {
		if !strings.HasPrefix(mc, "mc") {
			continue
		}
		for _, dimm := range r.readDir(sectionMemory, dir, mc) {
			if !strings.HasPrefix(dimm, "dimm") {
				continue
			}
			module := MemoryModuleIdentity{
				Locator:    r.read(sectionMemory, dir, mc, dimm, "dimm_label"),
				Serial:     r.read(sectionMemory, dir, mc, dimm, "dimm_serial"),
				PartNumber: r.read(sectionMemory, dir, mc, dimm, "dimm_part_number"),
			}
			if module != (MemoryModuleIdentity{}) {
				modules = append(modules, module)
			}
		}
	}
	return modules
}

func (r *linuxReader) secureBootState() string {
	const dir = "sys/firmware/efi/efivars"
	for _, name := range r.readDir(sectionSecureBoot, dir) {
		if !strings.HasPrefix(name, "SecureBoot-") {
			continue
		}
		data := r.readBytes(sectionSecureBoot, dir, name)
		if len(data) == 0 {
			continue
		}
		if data[len(data)-1] == 1 {
			return "enabled"
		}
		return "disabled"
	}
	return ""
}

func (r *linuxReader) tpm() TPMIdentity {
	tpm := TPMIdentity{Present: r.exists(tpmDir)}
	if cert := r.readBytes(sectionTPM, tpmDir, "device/ekcert"); len(cert) > 0 {
		sum := sha256.Sum256(cert)
		tpm.EKFingerprint = base64.StdEncoding.EncodeToString(sum[:])
	}
	return tpm
}

// machineID returns the ID of the installation. systemd makes a new one at each boot when
// it cannot store it, and then keeps it in /run.
func (r *linuxReader) machineID() string {
	if r.exists("run/machine-id") {
		return ""
	}
	id := r.read(sectionMachineID, "etc/machine-id")
	if id == "uninitialized" {
		return ""
	}
	return id
}

func blockDeviceNumber(path string) (string, error) {
	var stat unix.Stat_t
	if err := unix.Stat(path, &stat); err != nil {
		return "", fmt.Errorf("stat %s: %w", path, err)
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFBLK {
		return "", nil
	}
	rdev := uint64(stat.Rdev) //nolint:unconvert // the type differs between architectures
	return fmt.Sprintf("%d:%d", unix.Major(rdev), unix.Minor(rdev)), nil
}
