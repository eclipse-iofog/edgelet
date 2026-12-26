//go:build !windows

package fsutil

import (
	"os"
	"syscall"
)

// FileID identifies one file on the host, whatever name it is read through.
type FileID struct {
	Dev uint64
	Ino uint64
}

// Links returns the identity of a file and how many hard links it has.
func Links(info os.FileInfo) (id FileID, links uint64, ok bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return FileID{}, 0, false
	}
	// The field types differ by platform.
	return FileID{Dev: uint64(st.Dev), Ino: uint64(st.Ino)}, uint64(st.Nlink), true //nolint:gosec,unconvert,nolintlint // widening or same size
}
