// Package stopintent holds one-shot markers that tell a running Edgelet
// process how to treat microservices at its next stop. The files live under
// /run/edgelet, so a reboot clears them.
package stopintent

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/eclipse-iofog/edgelet/internal/constants"
)

// Marker is a one-shot stop instruction.
type Marker string

const (
	// Drain asks the daemon to stop microservices before it exits, whatever shutdownPolicy says.
	Drain Marker = "drain-on-stop"
	// HandOver asks the process that runs containerd (runtime-bootstrap, or the
	// daemon on a one-service node) to exit without stopping microservices,
	// because another Edgelet process takes them over. A drain request wins.
	HandOver Marker = "hand-over"
)

var runDir = constants.EdgeletRunDir

// SetRunDir overrides the marker directory and returns a restore function (tests only).
func SetRunDir(dir string) func() {
	prev := runDir
	runDir = dir
	return func() { runDir = prev }
}

func path(m Marker) string { return filepath.Join(runDir, string(m)) }

// Request writes the marker.
func Request(m Marker) error {
	if err := os.MkdirAll(runDir, 0o755); err != nil { // #nosec G301 -- /run/edgelet must be traversable
		return err
	}
	return os.WriteFile(path(m), []byte("requested\n"), 0o600)
}

// Requested reports whether the marker is set.
func Requested(m Marker) bool {
	_, err := os.Stat(path(m))
	return err == nil
}

// Clear removes the marker. A missing marker is not an error.
func Clear(m Marker) error {
	err := os.Remove(path(m))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
