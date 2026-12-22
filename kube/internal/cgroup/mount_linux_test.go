package cgroup

import (
	"testing"

	"golang.org/x/sys/unix"
)

func TestKindOfType(t *testing.T) {
	for fsType, want := range map[int64]mountKind{
		unix.CGROUP2_SUPER_MAGIC: mountV2,
		unix.SYSFS_MAGIC:         mountNone,
		unix.TMPFS_MAGIC:         mountOther,
	} {
		if got := kindOfType(fsType); got != want {
			t.Errorf("type %x: %d, want %d", fsType, got, want)
		}
	}
}
