package backup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

const (
	// workName is where a backup keeps its snapshot of the database.
	workName = ".backup-work"
	// holdName is the lock file of the server and of a restore.
	holdName = "server.lock"
)

var (
	errBusy = errors.New("another backup or restore of this node is running")
	errHeld = errors.New("the edgelet-kube server or a restore is running")
)

// lock keeps other backups and restores of the node away until the returned
// function is called. The kernel drops the lock when the process ends.
func lock(dataDir string) (func(), error) {
	return flock(dataDir, os.O_RDONLY, errBusy)
}

// Hold keeps a restore and the server apart, because a restore replaces the
// files that the server has open. The server calls it before it reads them and
// holds it until it ends. runDir is a directory that is empty after a boot.
func Hold(runDir string) (func(), error) {
	if err := os.MkdirAll(runDir, 0o755); err != nil { // #nosec G301 -- containerd and CNI traverse this directory
		return nil, err
	}
	return flock(filepath.Join(runDir, holdName), os.O_RDWR|os.O_CREATE, errHeld)
}

func flock(path string, flag int, busy error) (func(), error) {
	file, err := os.OpenFile(path, flag, 0o600) // #nosec G304 -- a fixed name, or the data directory of this node
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, busy
		}
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return func() { _ = file.Close() }, nil
}

// Clean removes what a backup or a restore left when a power cut or a kill
// ended it. These files have copies of the database and of the keys. It does
// nothing while a backup runs. Call it after Finish, with Hold.
func Clean(node Node) error {
	unlock, err := lock(node.DataDir)
	if errors.Is(err, errBusy) || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unlock()
	// With a record, the files are still needed.
	if there, err := exists(node.record()); err != nil || there {
		return err
	}
	left := []string{filepath.Join(node.DataDir, workName), node.record() + newSuffix}
	for _, item := range targets(node) {
		left = append(left, item.path+newSuffix)
	}
	for _, path := range left {
		if err := os.RemoveAll(path); err != nil {
			return fmt.Errorf("remove what an interrupted backup or restore left: %w", err)
		}
	}
	return nil
}
