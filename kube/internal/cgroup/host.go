package cgroup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Root is where the cgroup v2 filesystem must be mounted.
const Root = "/sys/fs/cgroup"

// required are the controllers kubelet needs to enforce pod limits.
var required = []string{"cpu", "cpuset", "memory", "pids"}

// ErrNotV2 reports a host whose cgroup filesystem is mounted but is not v2.
var ErrNotV2 = errors.New("cgroup v2 is not mounted at " + Root)

type mountKind int

const (
	mountNone mountKind = iota
	mountOther
	mountV2
)

// CheckHost returns an error that names the fix when the host cannot run pods.
// ErrNotV2 is in the chain when cgroup v1 or a hybrid layout is mounted.
func CheckHost(driver Driver) error {
	kind, err := kindOf(Root)
	if err != nil {
		return err
	}
	return checkHost(driver, Root, kind)
}

func checkHost(driver Driver, root string, kind mountKind) error {
	switch kind {
	case mountNone:
		return fmt.Errorf("no cgroup filesystem is mounted at %s: %s", Root, mountFix(driver))
	case mountOther:
		return fmt.Errorf("%w: %s", ErrNotV2, versionFix(driver))
	case mountV2:
	}
	body, err := os.ReadFile(filepath.Join(root, "cgroup.controllers")) // #nosec G304 -- fixed cgroup root
	if err != nil {
		return fmt.Errorf("read cgroup controllers: %w", err)
	}
	available := strings.Fields(string(body))
	var missing []string
	for _, name := range required {
		if !slices.Contains(available, name) {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("cgroup controllers %s are not available in %s: enable them in the kernel or its command line (for example cgroup_enable=memory), check that no cgroup v1 mount holds them, and reboot",
			strings.Join(missing, ", "), Root)
	}
	return nil
}

func mountFix(driver Driver) string {
	if driver == Systemd {
		return "systemd mounts it at boot, so check why that failed"
	}
	return "mount cgroup v2 there at boot. On OpenRC run: rc-update add cgroups sysinit && rc-service cgroups start"
}

func versionFix(driver Driver) string {
	if driver == Systemd {
		return "boot with systemd.unified_cgroup_hierarchy=1 on the kernel command line"
	}
	return `mount only cgroup v2 there at boot. On OpenRC set rc_cgroup_mode="unified" in /etc/rc.conf and reboot`
}
