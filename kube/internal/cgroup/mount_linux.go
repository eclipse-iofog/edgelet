package cgroup

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func kindOf(root string) (mountKind, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(root, &stat); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return mountNone, nil
		}
		return mountNone, fmt.Errorf("read filesystem type of %s: %w", root, err)
	}
	return kindOfType(int64(stat.Type)), nil //nolint:unconvert // the field is 32 bits wide on some architectures
}

// kindOfType classifies the filesystem at the cgroup root. An unmounted root
// shows the sysfs directory below it. A v1 or hybrid host has a tmpfs there.
func kindOfType(fsType int64) mountKind {
	switch fsType {
	case unix.CGROUP2_SUPER_MAGIC:
		return mountV2
	case unix.SYSFS_MAGIC:
		return mountNone
	}
	return mountOther
}
