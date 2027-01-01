//go:build unix

package gps

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// openPort opens the receiver for reading.
//
// O_NOCTTY keeps the serial port from becoming the controlling terminal of the
// daemon, so the receiver has no effect on the process. O_NONBLOCK lets Close end a
// pending read.
//
// A serial port is set to raw mode, so the kernel passes the data on as it arrives.
// It has 8 data bits and no parity then. The speed stays as the operating system set it.
func openPort(path string) (io.ReadCloser, error) {
	path = filepath.Clean(path)
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	if term.IsTerminal(fd) {
		if _, err := term.MakeRaw(fd); err != nil {
			return nil, errors.Join(fmt.Errorf("set %s to raw mode: %w", path, err), unix.Close(fd))
		}
	}
	return os.NewFile(uintptr(fd), path), nil // #nosec G115 -- a descriptor from a successful open is never negative
}
