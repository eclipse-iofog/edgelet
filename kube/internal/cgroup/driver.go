package cgroup

import (
	"fmt"
	"os"
)

// Driver is the cgroup manager used by kubelet, containerd, and every
// runc-type runtime. All of them get the same value.
type Driver string

const (
	// Systemd asks systemd to create the cgroups.
	Systemd Driver = "systemd"
	// Cgroupfs writes the cgroup filesystem directly.
	Cgroupfs Driver = "cgroupfs"
)

// systemdDir exists only while systemd is the init system. See sd_booted(3).
const systemdDir = "/run/systemd/system"

// Detect returns the driver for this host and the reason for it.
// The server calls it once and passes the driver on.
func Detect() (Driver, string) {
	return detect(systemdDir)
}

func detect(dir string) (Driver, string) {
	info, err := os.Lstat(dir)
	if err == nil && info.IsDir() {
		return Systemd, dir + " exists, so systemd is the init system"
	}
	return Cgroupfs, dir + " is not a directory, so systemd is not the init system"
}

// Parse returns the driver with this name.
func Parse(name string) (Driver, error) {
	switch driver := Driver(name); driver {
	case Systemd, Cgroupfs:
		return driver, nil
	}
	return "", fmt.Errorf("cgroup driver %q is not %s or %s", name, Systemd, Cgroupfs)
}
