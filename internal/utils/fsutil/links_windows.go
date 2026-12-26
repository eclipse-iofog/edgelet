//go:build windows

package fsutil

import "os"

// FileID identifies one file on the host, whatever name it is read through.
type FileID struct {
	Dev uint64
	Ino uint64
}

// Links reports ok=false: the link count is not read on this platform.
func Links(os.FileInfo) (id FileID, links uint64, ok bool) {
	return FileID{}, 0, false
}
