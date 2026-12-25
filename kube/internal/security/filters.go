package security

import (
	"os"
	"path/filepath"
	"strings"
)

// Seccomp reports whether the kernel can filter system calls. root is the
// directory that holds /proc.
func Seccomp(root string) bool {
	status, err := os.ReadFile(filepath.Join(root, "proc/self/status")) // #nosec G304 -- fixed path
	return err == nil && strings.Contains(string(status), "\nSeccomp:")
}

// AppArmorState is what containerd does with AppArmor on this host.
type AppArmorState int

const (
	// AppArmorOff is a host without AppArmor.
	AppArmorOff AppArmorState = iota
	// AppArmorOn gives every container the default profile.
	AppArmorOn
	// AppArmorNoParser is a host with AppArmor, but without the program that
	// loads a profile. Containers run without one.
	AppArmorNoParser
)

// AppArmor looks at the same files as containerd, which says nothing when it
// leaves a container without a profile.
func AppArmor(root string) AppArmorState {
	if _, err := os.Stat(filepath.Join(root, "sys/kernel/security/apparmor")); err != nil {
		return AppArmorOff
	}
	enabled, err := os.ReadFile(filepath.Join(root, "sys/module/apparmor/parameters/enabled")) // #nosec G304 -- fixed path
	if err != nil || !strings.HasPrefix(string(enabled), "Y") {
		return AppArmorOff
	}
	if _, err := os.Stat(filepath.Join(root, "sbin/apparmor_parser")); err != nil {
		return AppArmorNoParser
	}
	return AppArmorOn
}
