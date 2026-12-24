//go:build linux

package containerd

import (
	"bytes"
	"os"
	"path/filepath"
)

const bootIDFile = "boot-id"

var kernelBootIDPath = "/proc/sys/kernel/random/boot_id"

// hostRebooted reports whether the host has started since recordBoot. It is
// false when that is not known.
func hostRebooted(state string) bool {
	last, err := os.ReadFile(filepath.Join(state, bootIDFile)) // #nosec G304 -- file in the containerd state directory
	if err != nil {
		return false
	}
	now, err := os.ReadFile(kernelBootIDPath)
	return err == nil && !bytes.Equal(last, now)
}

func recordBoot(state string) error {
	now, err := os.ReadFile(kernelBootIDPath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(state, 0o755); err != nil { // #nosec G301 -- same mode as the runtime preparation uses
		return err
	}
	return os.WriteFile(filepath.Join(state, bootIDFile), now, 0o600) // #nosec G703 -- fixed file name in the containerd state directory
}
