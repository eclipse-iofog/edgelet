//go:build windows

package gps

import (
	"errors"
	"io"
)

// openPort is not supported on Windows.
func openPort(_ string) (io.ReadCloser, error) {
	return nil, errors.New("gps serial devices are not supported on windows")
}
