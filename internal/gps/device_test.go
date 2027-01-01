package gps

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	fixA        = "$GNRMC,132909.00,A,4059.43459,N,02903.44495,E,0.189,,131026,,,A*6E"
	fixAPlace   = "40.99058,29.05742"
	fixAGGA     = "$GNGGA,132909.00,4059.43459,N,02903.44495,E,1,06,3.38,38.8,M,37.5,M,,*79"
	fixB        = "$GNRMC,132910.00,A,4059.42910,N,02903.43836,E,0.092,,131026,,,A*6E"
	fixBPlace   = "40.99048,29.05731"
	voidRMC     = "$GNRMC,132843.00,V,,,,,,,,,,N*6C"
	waitLimit   = 5 * time.Second
	settleDelay = 50 * time.Millisecond
)

// fakeReceiver stands in for the serial device. Each open gives a new connection.
type fakeReceiver struct {
	mu      sync.Mutex
	missing bool
	opens   int
	closes  int
	writer  *io.PipeWriter
	opened  chan struct{}
}

type fakePort struct {
	*io.PipeReader
	receiver *fakeReceiver
	once     sync.Once
}

func (p *fakePort) Close() error {
	p.once.Do(func() {
		p.receiver.mu.Lock()
		p.receiver.closes++
		p.receiver.mu.Unlock()
	})
	return p.PipeReader.Close()
}

func newFakeReceiver() *fakeReceiver {
	return &fakeReceiver{opened: make(chan struct{}, 100)}
}

func (r *fakeReceiver) open(string) (io.ReadCloser, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.opens++
	if r.missing {
		return nil, errors.New("no such file or directory")
	}
	reader, writer := io.Pipe()
	r.writer = writer
	r.opened <- struct{}{}
	return &fakePort{PipeReader: reader, receiver: r}, nil
}

func (r *fakeReceiver) send(t *testing.T, data ...string) {
	t.Helper()
	r.mu.Lock()
	writer := r.writer
	r.mu.Unlock()
	for _, line := range data {
		if _, err := io.WriteString(writer, line+"\r\n"); err != nil {
			t.Fatalf("receiver write: %v", err)
		}
	}
}

func (r *fakeReceiver) setMissing(missing bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.missing = missing
	if missing && r.writer != nil {
		_ = r.writer.CloseWithError(errors.New("input/output error"))
	}
}

func (r *fakeReceiver) waitOpen(t *testing.T) {
	t.Helper()
	select {
	case <-r.opened:
	case <-time.After(waitLimit):
		t.Fatal("the device was not opened")
	}
}

type fakeClock struct {
	mu     sync.Mutex
	offset time.Duration
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Add(c.offset)
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.offset += d
}

func startTestDevice(t *testing.T, receiver *fakeReceiver) (*DeviceHandler, *fakeClock) {
	t.Helper()
	clock := &fakeClock{}
	d := NewDeviceHandler("/dev/test-receiver")
	d.open = receiver.open
	d.now = clock.now
	d.minDelay = time.Millisecond
	d.Start()
	t.Cleanup(d.Stop)
	return d, clock
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(waitLimit)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout: %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func waitPosition(t *testing.T, d *DeviceHandler, want string) {
	t.Helper()
	waitFor(t, "position "+want, func() bool {
		got, err := d.Position()
		return err == nil && got == want
	})
}

func waitError(t *testing.T, d *DeviceHandler, want error) {
	t.Helper()
	waitFor(t, "error "+want.Error(), func() bool {
		_, err := d.Position()
		return errors.Is(err, want)
	})
}

// The reader must not stop at a number of lines. With more data than one scan took
// before, the position fell behind by minutes.
func TestDevice_NewestPositionWinsAfterMuchData(t *testing.T) {
	receiver := newFakeReceiver()
	d, _ := startTestDevice(t, receiver)
	receiver.waitOpen(t)
	for range 1000 {
		receiver.send(t, fixA, checksummed("GPGSV,1,1,00"))
	}
	receiver.send(t, fixB)
	waitPosition(t, d, fixBPlace)
}

func TestDevice_NoFixIsNotADeviceFault(t *testing.T) {
	receiver := newFakeReceiver()
	d, _ := startTestDevice(t, receiver)
	receiver.waitOpen(t)
	if _, err := d.Position(); !errors.Is(err, errReceiverStarts) {
		t.Fatalf("error %v before the first data, want %v", err, errReceiverStarts)
	}
	receiver.send(t, checksummed("GNGSA,A,1,,,,,,,,,,,,,99.99,99.99,99.99"))
	waitError(t, d, errNoFix)
	receiver.send(t, fixAGGA)
	waitPosition(t, d, fixAPlace)
	receiver.send(t, voidRMC)
	waitError(t, d, errNoFix)
}

func TestDevice_SilentOrUnreadableReceiverIsAFault(t *testing.T) {
	tests := []struct {
		name string
		data []string
	}{
		{"silent", nil},
		{"wrong speed", []string{"\x00\xf8\x80garbage", "$GNRMC,garbage*00"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			receiver := newFakeReceiver()
			d, clock := startTestDevice(t, receiver)
			receiver.waitOpen(t)
			receiver.send(t, tt.data...)
			clock.advance(receiverSilentLimit + time.Second)
			waitError(t, d, errNoReadableData)
		})
	}
}

func TestDevice_OldPositionIsNotReported(t *testing.T) {
	receiver := newFakeReceiver()
	d, clock := startTestDevice(t, receiver)
	receiver.waitOpen(t)
	receiver.send(t, fixA)
	waitPosition(t, d, fixAPlace)
	clock.advance(receiverSilentLimit + time.Second)
	if _, err := d.Position(); !errors.Is(err, errNoReadableData) {
		t.Fatalf("error %v, want %v", err, errNoReadableData)
	}
	// The receiver sends again, but no position sentence.
	receiver.send(t, checksummed("GPGSV,1,1,00"))
	waitError(t, d, errNoFix)
}

func TestDevice_OpensAgainAfterUnplug(t *testing.T) {
	receiver := newFakeReceiver()
	d, clock := startTestDevice(t, receiver)
	receiver.waitOpen(t)
	receiver.send(t, fixA)
	waitPosition(t, d, fixAPlace)

	receiver.setMissing(true)
	waitFor(t, "a failed open", func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.lastErr != nil && strings.Contains(d.lastErr.Error(), "no such file")
	})
	if got, err := d.Position(); err != nil || got != fixAPlace {
		t.Fatalf("position %q, %v just after the unplug, want the last one", got, err)
	}
	clock.advance(receiverSilentLimit + time.Second)
	if _, err := d.Position(); err == nil || errors.Is(err, errNoFix) {
		t.Fatalf("error %v, want a device fault", err)
	}

	receiver.setMissing(false)
	receiver.waitOpen(t)
	receiver.send(t, fixB)
	waitPosition(t, d, fixBPlace)
}

func TestDevice_MissingAtStartIsOpenedLater(t *testing.T) {
	receiver := newFakeReceiver()
	receiver.setMissing(true)
	d, _ := startTestDevice(t, receiver)
	select {
	case <-d.news:
	case <-time.After(waitLimit):
		t.Fatal("no news about the missing device")
	}
	if _, err := d.Position(); err == nil || !strings.Contains(err.Error(), "no such file") {
		t.Fatalf("error %v, want the open error", err)
	}
	receiver.setMissing(false)
	receiver.waitOpen(t)
	receiver.send(t, fixA)
	waitPosition(t, d, fixAPlace)
	select {
	case <-d.news:
	case <-time.After(waitLimit):
		t.Fatal("no news about the first position")
	}
}

func TestDevice_StopClosesThePort(t *testing.T) {
	receiver := newFakeReceiver()
	d, _ := startTestDevice(t, receiver)
	receiver.waitOpen(t)
	d.Stop()
	select {
	case <-d.done:
	default:
		t.Fatal("the reader still runs after Stop")
	}
	receiver.mu.Lock()
	defer receiver.mu.Unlock()
	if receiver.opens != 1 || receiver.closes != 1 {
		t.Fatalf("opens %d, closes %d, want 1 and 1", receiver.opens, receiver.closes)
	}
}

func TestDevice_PanicDoesNotEndTheReader(t *testing.T) {
	receiver := newFakeReceiver()
	d := NewDeviceHandler("/dev/test-receiver")
	d.minDelay = time.Millisecond
	first := true
	d.open = func(path string) (io.ReadCloser, error) {
		if first {
			first = false
			panic("driver")
		}
		return receiver.open(path)
	}
	d.Start()
	t.Cleanup(d.Stop)
	receiver.waitOpen(t)
	receiver.send(t, fixA)
	waitPosition(t, d, fixAPlace)
}

func TestReadLine_SkipsLongLines(t *testing.T) {
	long := strings.Repeat("x", 3*maxNMEALineLength)
	reader := bufio.NewReaderSize(strings.NewReader(long+"\nshort\n"+long), maxNMEALineLength)
	if line, err := readLine(reader); err != nil || line != "short\n" {
		t.Fatalf("line %q, %v", line, err)
	}
	if _, err := readLine(reader); !errors.Is(err, io.EOF) {
		t.Fatalf("error %v, want EOF", err)
	}
}

func TestParseLine(t *testing.T) {
	tests := []struct {
		name     string
		line     string
		readable bool
		position bool
	}{
		{"fix", fixA + "\r\n", true, true},
		{"no fix", voidRMC, true, true},
		{"fix after binary data", "\xb5\x62\x01$\x02" + fixA, true, true},
		{"other sentence", checksummed("GPGSV,1,1,00"), true, false},
		{"wrong checksum", strings.Replace(fixA, "*6E", "*6F", 1), false, false},
		{"cut sentence", fixA[20:], false, false},
		{"empty", "\r\n", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg, readable := parseLine(tt.line)
			if readable != tt.readable || (msg != nil) != tt.position {
				t.Fatalf("readable %v, message %v", readable, msg)
			}
		})
	}
}

func checksummed(body string) string {
	var sum byte
	for i := 0; i < len(body); i++ {
		sum ^= body[i]
	}
	return fmt.Sprintf("$%s*%02X", body, sum)
}
