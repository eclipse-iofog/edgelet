package gps

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const signalChildEnv = "EDGELET_TEST_GPS_SIGNAL_CHILD"

// openPTY gives a pseudo-terminal: the receiver end and the path of the serial device.
func openPTY(t *testing.T) (*os.File, string) {
	t.Helper()
	receiver, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo-terminal: %v", err)
	}
	t.Cleanup(func() { _ = receiver.Close() })
	fd := int(receiver.Fd())
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		t.Skipf("unlock pseudo-terminal: %v", err)
	}
	number, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	if err != nil {
		t.Skipf("pseudo-terminal number: %v", err)
	}
	return receiver, fmt.Sprintf("/dev/pts/%d", number)
}

func startPTYDevice(t *testing.T, path string) *DeviceHandler {
	t.Helper()
	d := NewDeviceHandler(path)
	d.minDelay = 10 * time.Millisecond
	d.Start()
	t.Cleanup(d.Stop)
	return d
}

func openHandles(t *testing.T, path string) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, entry := range entries {
		if target, err := os.Readlink("/proc/self/fd/" + entry.Name()); err == nil && target == path {
			count++
		}
	}
	return count
}

func TestPort_ReadsAndReleasesASerialDevice(t *testing.T) {
	receiver, path := openPTY(t)
	d := startPTYDevice(t, path)
	waitFor(t, "an open port", func() bool { return openHandles(t, path) == 1 })

	// Half a line must not keep the reader from being stopped or from the next data.
	if _, err := receiver.WriteString(fixA[:30]); err != nil {
		t.Fatal(err)
	}
	time.Sleep(settleDelay)
	if _, err := receiver.WriteString(fixA[30:] + "\r\n" + fixB[:30]); err != nil {
		t.Fatal(err)
	}
	waitPosition(t, d, fixAPlace)

	started := time.Now()
	d.Stop()
	if took := time.Since(started); took >= readerStopLimit {
		t.Fatalf("Stop took %s", took)
	}
	if got := openHandles(t, path); got != 0 {
		t.Fatalf("%d open handles after Stop, want 0", got)
	}
}

// The receiver must not be able to stop or reload Edgelet. The child is a session leader
// without a controlling terminal, as Edgelet is as a service.
func TestPort_ReceiverSendsNoSignals(t *testing.T) {
	if path := os.Getenv(signalChildEnv); path != "" {
		runSignalChild(t, path)
		return
	}
	receiver, path := openPTY(t)
	child := exec.Command(os.Args[0], "-test.run=^TestPort_ReceiverSendsNoSignals$", "-test.v") // #nosec G204 -- the test binary itself
	child.Env = append(os.Environ(), signalChildEnv+"="+path)
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	var output strings.Builder
	child.Stdout, child.Stderr = &output, &output
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() { finished <- child.Wait() }()

	// Control characters, then a position that tells the child that they arrived.
	stop := time.After(waitLimit)
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	unplugged := false
	for {
		select {
		case err := <-finished:
			if err != nil || !unplugged {
				t.Fatalf("child ended with %v, unplugged %v\n%s", err, unplugged, output.String())
			}
			return
		case <-stop:
			_ = child.Process.Kill()
			t.Fatalf("child did not finish: %v\n%s", <-finished, output.String())
		case <-ticker.C:
			if unplugged {
				continue
			}
			if _, err := receiver.WriteString("\x03\x1c\x1a\r\n" + fixA + "\r\n"); err != nil {
				t.Fatal(err)
			}
			if childHasPosition(child.Process.Pid) {
				unplugged = true
				_ = receiver.Close()
			}
		}
	}
}

// childHasPosition looks for the name that the child gives itself once it has read a position.
func childHasPosition(pid int) bool {
	name, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	return err == nil && strings.TrimSpace(string(name)) == "gps-read"
}

func runSignalChild(t *testing.T, path string) {
	signals := make(chan os.Signal, 10)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTSTP, syscall.SIGHUP)
	d := startPTYDevice(t, path)
	waitPosition(t, d, fixAPlace)
	if err := os.WriteFile(fmt.Sprintf("/proc/%d/comm", os.Getpid()), []byte("gps-read"), 0); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the unplug", func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.lastErr != nil
	})
	select {
	case got := <-signals:
		t.Fatalf("the receiver caused the signal %v", got)
	case <-time.After(200 * time.Millisecond):
	}
}
