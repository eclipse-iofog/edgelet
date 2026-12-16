//go:build darwin

package format

import (
	"os"

	"golang.org/x/sys/unix"
)

func cloneFile(src, dst string) error {
	if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
		return err
	}
	return unix.Clonefile(src, dst, unix.CLONE_NOFOLLOW)
}
