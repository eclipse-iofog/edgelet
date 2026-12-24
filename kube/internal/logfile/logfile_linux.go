// Package logfile keeps the server log at a bounded size.
package logfile

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

const (
	// maxSize is the size at which the log is rotated.
	maxSize = 10 << 20
	// maxFiles is the number of files kept, the current one included.
	maxFiles = 5
	// interval is the time between two looks at the file.
	interval = time.Second
)

// Start sends standard output and standard error to the file at path and
// keeps it at a bounded size until ctx ends. Containerd writes there too.
// also copies the log to the old standard error.
//
// With an empty path the output stays where it is. When the service file
// already appends it to a file, that file is rotated.
//
// The file is copied and emptied in place. Every process that writes to it
// keeps its open file, and a crash message still reaches the file.
func Start(ctx context.Context, path string, also bool) error {
	var tee io.Writer
	if path == "" {
		path = appendedFile(os.Stdout)
		if path == "" {
			return nil
		}
	} else {
		if also {
			old, err := unix.FcntlInt(os.Stderr.Fd(), unix.F_DUPFD_CLOEXEC, 3)
			if err != nil {
				return fmt.Errorf("keep standard error: %w", err)
			}
			tee = os.NewFile(uintptr(old), "stderr")
		}
		if err := redirect(path); err != nil {
			return err
		}
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0) // #nosec G304 -- log file chosen by the operator
	if err != nil {
		return fmt.Errorf("open log file: %w", err)
	}
	start, err := file.Seek(0, io.SeekEnd)
	if err != nil {
		_ = file.Close()
		return fmt.Errorf("open log file: %w", err)
	}
	keeper := &keeper{path: path, file: file, tee: tee, copied: start, maxSize: maxSize, maxFiles: maxFiles}
	go keeper.run(ctx, interval)
	return nil
}

// redirect points standard output and standard error at the file.
func redirect(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { // #nosec G301 -- log directories are readable
		return fmt.Errorf("create log directory: %w", err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640) // #nosec G302 G304 -- log file chosen by the operator, group readable
	if err != nil {
		return fmt.Errorf("open log file: %w", err)
	}
	defer func() { _ = file.Close() }()
	for _, target := range []int{unix.Stdout, unix.Stderr} {
		if err := unix.Dup3(int(file.Fd()), target, 0); err != nil {
			return fmt.Errorf("write to the log file: %w", err)
		}
	}
	return nil
}

// appendedFile is the path of the file that out appends to. It is empty for
// a terminal, a pipe, and a file opened without append, because emptying that
// one would leave a hole.
func appendedFile(out *os.File) string {
	info, err := out.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	flags, err := unix.FcntlInt(out.Fd(), unix.F_GETFL, 0)
	if err != nil || flags&unix.O_APPEND == 0 {
		return ""
	}
	path, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", out.Fd()))
	if err != nil {
		return ""
	}
	if named, err := os.Stat(path); err != nil || !os.SameFile(named, info) {
		return ""
	}
	return path
}

// keeper rotates one log file.
type keeper struct {
	path string
	file *os.File
	// tee receives a copy of the log. It can be nil.
	tee io.Writer
	// copied is how much of the file tee has.
	copied   int64
	maxSize  int64
	maxFiles int
	failed   bool
}

func (k *keeper) run(ctx context.Context, every time.Duration) {
	defer func() { _ = k.file.Close() }()
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			k.copyNew()
			return
		case <-ticker.C:
		}
		k.copyNew()
		if err := k.rotate(); err != nil && !k.failed {
			// One line only. It goes to the file that cannot be rotated.
			k.failed = true
			_, _ = fmt.Fprintf(os.Stderr, "edgelet-kube: rotate log file: %v\n", err)
		}
	}
}

// copyNew gives tee what was written since the last call.
func (k *keeper) copyNew() {
	if k.tee == nil {
		return
	}
	written, _ := io.Copy(k.tee, io.NewSectionReader(k.file, k.copied, 1<<62))
	k.copied += written
}

// rotate moves the old copies one number up, copies the file to number 1, and
// empties it. Only a line written between the last read and the truncation is
// lost.
func (k *keeper) rotate() error {
	info, err := k.file.Stat()
	if err != nil {
		return err
	}
	if info.Size() < k.maxSize {
		return nil
	}
	for number := k.maxFiles - 1; number > 1; number-- {
		if err := os.Rename(k.numbered(number-1), k.numbered(number)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	kept, err := os.OpenFile(k.numbered(1), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, info.Mode().Perm()) // #nosec G304 -- beside the log file
	if err != nil {
		return err
	}
	_, err = io.Copy(kept, io.NewSectionReader(k.file, 0, 1<<62))
	if err := errors.Join(err, kept.Close()); err != nil {
		return err
	}
	k.copyNew()
	k.copied = 0
	return k.file.Truncate(0)
}

func (k *keeper) numbered(number int) string {
	return fmt.Sprintf("%s.%d", k.path, number)
}
