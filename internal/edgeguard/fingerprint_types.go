package edgeguard

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
)

// fingerprintSchema is the version of the fingerprint. Raise it with every change of what
// is read or how. A baseline of another version is replaced and not compared, so that an
// upgrade of Edgelet does not look like other hardware.
const fingerprintSchema = 2

// raidModel is the model of a software RAID.
const raidModel = "raid"

// FingerprintPayload is the hardware identity of the node. A normalized one is the baseline.
type FingerprintPayload struct {
	System          SystemIdentity             `json:"system"`
	BIOS            BIOSIdentity               `json:"bios"`
	Motherboard     MotherboardIdentity        `json:"motherboard"`
	CPU             CPUIdentity                `json:"cpu"`
	PCIDevices      []PCIDeviceIdentity        `json:"pciDevices"`
	PlatformDevices []PlatformDeviceIdentity   `json:"platformDevices,omitempty"`
	RootDisks       []DiskIdentity             `json:"rootDisks,omitempty"` // the disks that hold the root file system
	PrimaryNICs     []NICIdentity              `json:"primaryNICs"`
	USBDevices      []USBDeviceIdentity        `json:"usbDevices"`
	Optional        OptionalFingerprintSignals `json:"optional,omitempty"`
	// Unreadable names the sections with a value that exists but could not be read.
	Unreadable []string `json:"unreadable,omitempty"`
}

type SystemIdentity struct {
	UUID         string `json:"uuid,omitempty"`
	Serial       string `json:"serial,omitempty"`
	Manufacturer string `json:"manufacturer,omitempty"`
	Model        string `json:"model,omitempty"`
}

type BIOSIdentity struct {
	Manufacturer string `json:"manufacturer,omitempty"`
	Version      string `json:"version,omitempty"`
}

type MotherboardIdentity struct {
	Product string `json:"product,omitempty"`
	Serial  string `json:"serial,omitempty"`
}

type CPUIdentity struct {
	Vendor        string `json:"vendor,omitempty"`
	ModelName     string `json:"modelName,omitempty"`
	Family        string `json:"family,omitempty"`
	Model         string `json:"model,omitempty"`
	Stepping      int32  `json:"stepping"` // 0 is a value
	PhysicalCores int    `json:"physicalCores,omitempty"`
	// Processors are the built-in processors, such as 0-7, on Linux. Unlike the cores in
	// PhysicalCores, they stay the same when some are turned off.
	Processors string `json:"processors,omitempty"`
}

type PCIDeviceIdentity struct {
	Slot            string `json:"slot,omitempty"`
	Class           string `json:"class,omitempty"`
	VendorID        string `json:"vendorId,omitempty"`
	DeviceID        string `json:"deviceId,omitempty"`
	SubsystemVendor string `json:"subsystemVendor,omitempty"`
	SubsystemDevice string `json:"subsystemDevice,omitempty"`
}

type PlatformDeviceIdentity struct {
	Type  string `json:"type,omitempty"`
	Name  string `json:"name,omitempty"`
	Value string `json:"value,omitempty"`
}

type DiskIdentity struct {
	DeviceID string `json:"deviceId,omitempty"`
	Serial   string `json:"serial,omitempty"`
	WWN      string `json:"wwn,omitempty"`
	Model    string `json:"model,omitempty"`
}

type NICIdentity struct {
	Name      string `json:"name,omitempty"`
	MAC       string `json:"mac,omitempty"`
	LinkState string `json:"linkState,omitempty"`
}

type USBDeviceIdentity struct {
	BusPath      string `json:"busPath,omitempty"`
	VendorID     string `json:"vendorId,omitempty"`
	ProductID    string `json:"productId,omitempty"`
	Manufacturer string `json:"manufacturer,omitempty"`
	Product      string `json:"product,omitempty"`
	Serial       string `json:"serial,omitempty"`
}

type OptionalFingerprintSignals struct {
	MemoryModules []MemoryModuleIdentity `json:"memoryModules,omitempty"`
	Firmware      FirmwareIdentity       `json:"firmware,omitempty"`
	TPM           TPMIdentity            `json:"tpm,omitempty"`
	MachineID     string                 `json:"machineId,omitempty"`
}

type MemoryModuleIdentity struct {
	Locator    string `json:"locator,omitempty"`
	Serial     string `json:"serial,omitempty"`
	PartNumber string `json:"partNumber,omitempty"`
}

type FirmwareIdentity struct {
	SecureBootState string `json:"secureBootState,omitempty"`
}

type TPMIdentity struct {
	Present       bool   `json:"present,omitempty"`
	EKFingerprint string `json:"ekFingerprint,omitempty"`
}

// noteUnreadable records that a value of the section could not be read.
func (p *FingerprintPayload) noteUnreadable(section string, err error) {
	if err == nil {
		return
	}
	logging.LogDebug(moduleName, fmt.Sprintf("Cannot read %s: %v", section, err))
	p.Unreadable = append(p.Unreadable, section)
}

func normalizeString(v string) string {
	return strings.ToLower(strings.TrimSpace(v))
}

func normalizeFingerprintPayload(payload FingerprintPayload) FingerprintPayload {
	payload.System.UUID = normalizeString(payload.System.UUID)
	payload.System.Serial = normalizeString(payload.System.Serial)
	payload.System.Manufacturer = normalizeString(payload.System.Manufacturer)
	payload.System.Model = normalizeString(payload.System.Model)

	payload.BIOS.Manufacturer = normalizeString(payload.BIOS.Manufacturer)
	payload.BIOS.Version = normalizeString(payload.BIOS.Version)

	payload.Motherboard.Product = normalizeString(payload.Motherboard.Product)
	payload.Motherboard.Serial = normalizeString(payload.Motherboard.Serial)

	payload.CPU.Vendor = normalizeString(payload.CPU.Vendor)
	payload.CPU.ModelName = normalizeString(payload.CPU.ModelName)
	payload.CPU.Family = normalizeString(payload.CPU.Family)
	payload.CPU.Model = normalizeString(payload.CPU.Model)

	for i := range payload.PCIDevices {
		payload.PCIDevices[i].Slot = normalizeString(payload.PCIDevices[i].Slot)
		payload.PCIDevices[i].Class = normalizeString(payload.PCIDevices[i].Class)
		payload.PCIDevices[i].VendorID = normalizeString(payload.PCIDevices[i].VendorID)
		payload.PCIDevices[i].DeviceID = normalizeString(payload.PCIDevices[i].DeviceID)
		payload.PCIDevices[i].SubsystemVendor = normalizeString(payload.PCIDevices[i].SubsystemVendor)
		payload.PCIDevices[i].SubsystemDevice = normalizeString(payload.PCIDevices[i].SubsystemDevice)
	}
	slices.SortFunc(payload.PCIDevices, func(a, b PCIDeviceIdentity) int {
		return cmp.Compare(a.Slot+a.VendorID+a.DeviceID, b.Slot+b.VendorID+b.DeviceID)
	})
	payload.PCIDevices = dedupePCIDevices(payload.PCIDevices)

	for i := range payload.PlatformDevices {
		payload.PlatformDevices[i].Type = normalizeString(payload.PlatformDevices[i].Type)
		payload.PlatformDevices[i].Name = normalizeString(payload.PlatformDevices[i].Name)
		payload.PlatformDevices[i].Value = normalizeString(payload.PlatformDevices[i].Value)
	}
	slices.SortFunc(payload.PlatformDevices, func(a, b PlatformDeviceIdentity) int {
		return cmp.Compare(a.Type+a.Name+a.Value, b.Type+b.Name+b.Value)
	})

	for i := range payload.RootDisks {
		payload.RootDisks[i].DeviceID = normalizeString(payload.RootDisks[i].DeviceID)
		payload.RootDisks[i].Serial = normalizeString(payload.RootDisks[i].Serial)
		payload.RootDisks[i].WWN = normalizeString(payload.RootDisks[i].WWN)
		payload.RootDisks[i].Model = normalizeString(payload.RootDisks[i].Model)
	}
	slices.SortFunc(payload.RootDisks, func(a, b DiskIdentity) int {
		return cmp.Compare(a.WWN+a.Serial+a.Model+a.DeviceID, b.WWN+b.Serial+b.Model+b.DeviceID)
	})

	for i := range payload.PrimaryNICs {
		payload.PrimaryNICs[i].Name = normalizeString(payload.PrimaryNICs[i].Name)
		payload.PrimaryNICs[i].MAC = normalizeString(payload.PrimaryNICs[i].MAC)
		payload.PrimaryNICs[i].LinkState = normalizeString(payload.PrimaryNICs[i].LinkState)
	}
	slices.SortFunc(payload.PrimaryNICs, func(a, b NICIdentity) int {
		return cmp.Compare(a.MAC+a.Name, b.MAC+b.Name)
	})
	payload.PrimaryNICs = dedupeNICs(payload.PrimaryNICs)

	for i := range payload.USBDevices {
		payload.USBDevices[i].BusPath = normalizeString(payload.USBDevices[i].BusPath)
		payload.USBDevices[i].VendorID = normalizeString(payload.USBDevices[i].VendorID)
		payload.USBDevices[i].ProductID = normalizeString(payload.USBDevices[i].ProductID)
		payload.USBDevices[i].Manufacturer = normalizeString(payload.USBDevices[i].Manufacturer)
		payload.USBDevices[i].Product = normalizeString(payload.USBDevices[i].Product)
		payload.USBDevices[i].Serial = normalizeString(payload.USBDevices[i].Serial)
	}
	slices.SortFunc(payload.USBDevices, func(a, b USBDeviceIdentity) int {
		return cmp.Compare(a.BusPath+a.VendorID+a.ProductID, b.BusPath+b.VendorID+b.ProductID)
	})
	payload.USBDevices = dedupeUSBDevices(payload.USBDevices)

	payload.Optional.MachineID = normalizeString(payload.Optional.MachineID)
	payload.Optional.Firmware.SecureBootState = normalizeString(payload.Optional.Firmware.SecureBootState)
	payload.Optional.TPM.EKFingerprint = normalizeString(payload.Optional.TPM.EKFingerprint)

	for i := range payload.Optional.MemoryModules {
		payload.Optional.MemoryModules[i].Locator = normalizeString(payload.Optional.MemoryModules[i].Locator)
		payload.Optional.MemoryModules[i].Serial = normalizeString(payload.Optional.MemoryModules[i].Serial)
		payload.Optional.MemoryModules[i].PartNumber = normalizeString(payload.Optional.MemoryModules[i].PartNumber)
	}
	slices.SortFunc(payload.Optional.MemoryModules, func(a, b MemoryModuleIdentity) int {
		return cmp.Compare(a.Locator+a.Serial+a.PartNumber, b.Locator+b.Serial+b.PartNumber)
	})
	payload.Optional.MemoryModules = dedupeMemoryModules(payload.Optional.MemoryModules)

	slices.Sort(payload.Unreadable)
	payload.Unreadable = slices.Compact(payload.Unreadable)

	return payload
}

func dedupePCIDevices(items []PCIDeviceIdentity) []PCIDeviceIdentity {
	seen := make(map[string]struct{}, len(items))
	out := make([]PCIDeviceIdentity, 0, len(items))
	for _, item := range items {
		key := item.Slot + "|" + item.Class + "|" + item.VendorID + "|" + item.DeviceID + "|" + item.SubsystemVendor + "|" + item.SubsystemDevice
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, item)
	}
	return out
}

func dedupeNICs(items []NICIdentity) []NICIdentity {
	seen := make(map[string]struct{}, len(items))
	out := make([]NICIdentity, 0, len(items))
	for _, item := range items {
		key := item.Name + "|" + item.MAC + "|" + item.LinkState
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, item)
	}
	return out
}

func dedupeUSBDevices(items []USBDeviceIdentity) []USBDeviceIdentity {
	seen := make(map[string]struct{}, len(items))
	out := make([]USBDeviceIdentity, 0, len(items))
	for _, item := range items {
		key := item.BusPath + "|" + item.VendorID + "|" + item.ProductID + "|" + item.Serial
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, item)
	}
	return out
}

func dedupeMemoryModules(items []MemoryModuleIdentity) []MemoryModuleIdentity {
	seen := make(map[string]struct{}, len(items))
	out := make([]MemoryModuleIdentity, 0, len(items))
	for _, item := range items {
		key := item.Locator + "|" + item.Serial + "|" + item.PartNumber
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, item)
	}
	return out
}
