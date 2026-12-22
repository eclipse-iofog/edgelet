//go:build linux && cgo

package containerd

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// stopTimeout is how long containerd gets to stop before it is killed.
const stopTimeout = 5 * time.Second

// parentFD is the pipe end StartChild passes. It is the first extra file.
const parentFD = 3

// Child is a running containerd child.
type Child struct {
	cmd *exec.Cmd
	// alive is the write end of a pipe the child reads. The kernel closes it
	// when this process ends in any way, and the child then stops.
	alive *os.File
}

// StartChild re-execs this process as the containerd child.
// args are the flags after the child switch. The caller stops the process.
// The child also stops when this process ends without stopping it.
func StartChild(args []string, stdout, stderr io.Writer) (*Child, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("resolve executable: %w", err)
	}
	read, alive, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("start containerd: %w", err)
	}
	defer func() { _ = read.Close() }()
	args = append([]string{ChildArg, "--" + stopWithParentFlag + "=true"}, args...)
	cmd := exec.Command(exe, args...) // #nosec G204 -- re-exec this binary as the containerd child
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.ExtraFiles = []*os.File{read}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		_ = alive.Close()
		return nil, fmt.Errorf("start containerd: %w", err)
	}
	return &Child{cmd: cmd, alive: alive}, nil
}

// Pid is the process id of the child.
func (c *Child) Pid() int {
	if c == nil {
		return 0
	}
	return c.cmd.Process.Pid
}

// Stop ends the child, including its process group.
func (c *Child) Stop() {
	if c == nil {
		return
	}
	defer func() { _ = c.alive.Close() }()
	pid := c.cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		_, _ = c.cmd.Process.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(stopTimeout):
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		<-done
	}
}

// stopWithParent stops this process when the server that started it ends.
// Two containerd processes would wait for each other's database lock. Shims
// and containers keep running, as they do after a normal stop.
func stopWithParent() {
	// Shims must not inherit the pipe.
	unix.CloseOnExec(parentFD)
	pipe := os.NewFile(parentFD, "server")
	go func() {
		// Nothing is written, so the read returns when the server is gone.
		_, _ = pipe.Read(make([]byte, 1))
		_, _ = fmt.Fprintln(os.Stderr, "edgelet-kube: the server ended, stopping containerd")
		_ = unix.Kill(os.Getpid(), unix.SIGTERM)
		time.Sleep(stopTimeout)
		_ = unix.Kill(os.Getpid(), unix.SIGKILL)
	}()
}
