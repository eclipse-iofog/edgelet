// Package fsutil writes files so that they survive a sudden power loss.
//
// A plain write or rename returns before the data is on disk. After a power
// loss the file name can then exist with no content.
package fsutil

import (
	"errors"
	"fmt"
	"io"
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
	return writeAndClose(f, data)
}

func writeAndClose(f *os.File, data []byte) error {
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync %s: %w", f.Name(), err)
	}
	return f.Close()
}

// The functions that end in In work on a name inside an os.Root and only open regular
// files.

// ReadRegularFileIn returns up to limit bytes of the regular file name in root.
func ReadRegularFileIn(root *os.Root, name string, limit int64) ([]byte, error) {
	f, err := openRegularIn(root, name, os.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, limit))
}

// WriteFileIn writes data to name in root, sets mode, and returns once the data and
// the directory entry are on disk. An existing file is written in place.
func WriteFileIn(root *os.Root, name string, data []byte, mode os.FileMode) error {
	f, err := openRegularIn(root, name, os.O_WRONLY|os.O_CREATE, mode)
	if err != nil {
		return err
	}
	if err := errors.Join(f.Truncate(0), f.Chmod(mode)); err != nil {
		_ = f.Close()
		return err
	}
	if err := writeAndClose(f, data); err != nil {
		return err
	}
	return SyncDirIn(root, filepath.Dir(name))
}

// CreateFileIn creates name in root with data and mode, and flushes the data. It fails
// if name exists. The caller flushes the directory.
func CreateFileIn(root *os.Root, name string, data []byte, mode os.FileMode) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		return err
	}
	return writeAndClose(f, data)
}

// SyncDirIn is SyncDir for the directory name in root.
func SyncDirIn(root *os.Root, name string) error {
	if runtime.GOOS == windowsOS {
		return nil
	}
	d, err := openDirIn(root, name)
	if err != nil {
		return err
	}
	return syncAndCloseDir(d)
}

// ReadDirIn returns up to limit entries of the directory name in root.
func ReadDirIn(root *os.Root, name string, limit int) ([]fs.DirEntry, error) {
	d, err := openDirIn(root, name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = d.Close() }()
	entries, err := d.ReadDir(limit)
	if errors.Is(err, io.EOF) {
		err = nil // an empty directory
	}
	return entries, err
}

func openDirIn(root *os.Root, name string) (*os.File, error) {
	d, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	if info, err := d.Stat(); err != nil || !info.IsDir() {
		_ = d.Close()
		return nil, errors.Join(err, fmt.Errorf("%s is not a directory", name))
	}
	return d, nil
}

func openRegularIn(root *os.Root, name string, flag int, mode os.FileMode) (*os.File, error) {
	f, err := root.OpenFile(name, flag|syscall.O_NONBLOCK, mode)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a regular file", name)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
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
	return syncAndCloseDir(d)
}

func syncAndCloseDir(d *os.File) error {
	defer func() { _ = d.Close() }()
	if err := d.Sync(); err != nil && !errors.Is(err, syscall.EINVAL) && !errors.Is(err, errors.ErrUnsupported) {
		return fmt.Errorf("sync directory %s: %w", d.Name(), err)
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
