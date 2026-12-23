// Package fsutil writes files so that they survive a sudden power loss.
//
// A plain write or rename returns before the data is on disk. After a power
// loss the file name can then exist with no content.
package fsutil

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
)

const windowsOS = "windows"

// WriteFile writes data to path like os.WriteFile and returns once the data and
// the directory entry are on disk. The file is written in place, so symlinks,
// bind mounts and the mode of an existing file are kept.
func WriteFile(path string, data []byte, mode os.FileMode) error {
	if err := writeSynced(path, data, mode); err != nil {
		return err
	}
	return SyncDir(filepath.Dir(path))
}

// WriteFileAtomic replaces path with a new file that holds data. After a power
// loss the path has either the old or the new content.
func WriteFileAtomic(path string, data []byte, mode os.FileMode) error {
	tmp := path + ".tmp"
	if err := writeSynced(tmp, data, mode); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return SyncDir(filepath.Dir(path))
}

func writeSynced(path string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode) // #nosec G304 -- callers pass agent-owned paths
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync %s: %w", path, err)
	}
	return f.Close()
}

// SyncDir flushes the entries of a directory. It does nothing where the
// platform or the filesystem cannot sync a directory.
func SyncDir(dir string) error {
	if runtime.GOOS == windowsOS {
		return nil
	}
	d, err := os.Open(dir) // #nosec G304 -- callers pass agent-owned paths
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	if err := d.Sync(); err != nil && !errors.Is(err, syscall.EINVAL) && !errors.Is(err, errors.ErrUnsupported) {
		return fmt.Errorf("sync directory %s: %w", dir, err)
	}
	return nil
}

// SyncTree flushes every regular file and directory under root, root included.
// Symlinks are not followed. It does nothing on Windows, where a file must be
// open for writing to be flushed.
func SyncTree(root string) error {
	if runtime.GOOS == windowsOS {
		return nil
	}
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		switch {
		case entry.IsDir():
			return SyncDir(path)
		case entry.Type().IsRegular():
			return syncFile(path)
		default:
			return nil
		}
	})
}

func syncFile(path string) error {
	f, err := os.Open(path) // #nosec G304 -- path comes from walking an agent-owned directory
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := f.Sync(); err != nil {
		return fmt.Errorf("sync %s: %w", path, err)
	}
	return nil
}
