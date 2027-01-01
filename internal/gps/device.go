package gps

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/gps/nmea"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
)

const (
	deviceHandlerModuleName = "GPS Device Handler"
	maxNMEALineLength       = 512

	// receiverSilentLimit is how long a position or a silent receiver is accepted.
	// It also covers a receiver that is unplugged and plugged in again.
	receiverSilentLimit = 30 * time.Second

	minReopenDelay = time.Second
	maxReopenDelay = 30 * time.Second

	// readerStopLimit is how long Stop waits for the reader to let go of the port.
	readerStopLimit = time.Second
)

var (
	errNoFix          = errors.New("gps fix unavailable")
	errReceiverStarts = errors.New("gps receiver has not sent data yet")
	errNoReadableData = errors.New("no readable NMEA data from the GPS device")
)

// DeviceHandler reads a GPS receiver in the background. It reads all the time, so
// Position is the newest one and not one that waited in the buffer of the kernel.
// When the receiver is missing or goes away, it opens the device again.
type DeviceHandler struct {
	path     string
	open     func(path string) (io.ReadCloser, error)
	now      func() time.Time
	minDelay time.Duration
	// news gets a value when the first attempt to open the device fails, and when the
	// first position arrives after the device was opened.
	news   chan struct{}
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	mu         sync.Mutex
	port       io.ReadCloser
	openedAt   time.Time
	lastData   time.Time
	position   nmea.Message // newest RMC or GGA sentence, also without a fix
	positionAt time.Time
	lastErr    error
	warned     string // the fault that is in the log already, empty while data arrives
}

// NewDeviceHandler creates a handler for the receiver at path.
func NewDeviceHandler(path string) *DeviceHandler {
	return &DeviceHandler{
		path:     path,
		open:     openPort,
		now:      time.Now,
		minDelay: minReopenDelay,
		news:     make(chan struct{}, 1),
		done:     make(chan struct{}),
	}
}

// Start starts to read the receiver in the background. Call it once.
func (d *DeviceHandler) Start() {
	d.ctx, d.cancel = context.WithCancel(context.Background())
	go d.run()
}

// Stop closes the receiver and waits a short time for the reader to end.
func (d *DeviceHandler) Stop() {
	d.cancel()
	d.mu.Lock()
	port := d.port
	d.mu.Unlock()
	if port != nil {
		// The reader closes the port too. The second close only returns an error.
		_ = port.Close()
	}
	select {
	case <-d.done:
	case <-time.After(readerStopLimit):
		logging.LogWarn(deviceHandlerModuleName, "GPS device did not close in time: "+d.path)
	}
}

// Position returns the newest position as "lat,lon".
//
// errNoFix means that the receiver works but has no position. errReceiverStarts means
// that the device was opened just now. Any other error is a fault of the device.
func (d *DeviceHandler) Position() (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	now := d.now()
	if d.lastData.IsZero() || now.Sub(d.lastData) > receiverSilentLimit {
		switch {
		case d.lastErr != nil:
			return "", d.lastErr
		case d.openedAt.IsZero() || now.Sub(d.openedAt) <= receiverSilentLimit:
			return "", errReceiverStarts
		default:
			return "", errNoReadableData
		}
	}
	if d.position == nil || !d.position.IsValid() || now.Sub(d.positionAt) > receiverSilentLimit {
		return "", errNoFix
	}
	return formatCoordinates(d.position.GetLatitude(), d.position.GetLongitude()), nil
}

func (d *DeviceHandler) run() {
	defer close(d.done)

	delay := d.minDelay
	for d.ctx.Err() == nil {
		readable, err := d.readOnce()
		if d.ctx.Err() != nil {
			return
		}
		d.fail(err)
		if readable {
			delay = d.minDelay
		}
		select {
		case <-d.ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(2*delay, maxReopenDelay)
	}
}

// readOnce opens the device and reads it until that fails. readable tells whether the
// device sent any NMEA data.
func (d *DeviceHandler) readOnce() (readable bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic while reading the GPS device: %v", r)
			logging.LogError(deviceHandlerModuleName, "GPS device reader failed", err)
		}
	}()
	port, err := d.open(d.path)
	if err != nil {
		return false, err
	}
	defer func() {
		d.mu.Lock()
		d.port = nil
		d.mu.Unlock()
		_ = port.Close()
	}()

	d.mu.Lock()
	if d.ctx.Err() != nil {
		d.mu.Unlock()
		return false, d.ctx.Err()
	}
	d.port = port
	d.openedAt = d.now()
	d.lastErr = nil
	d.mu.Unlock()
	logging.LogDebug(deviceHandlerModuleName, "GPS device opened: "+d.path)

	reader := bufio.NewReaderSize(port, maxNMEALineLength)
	first := true
	for {
		line, err := readLine(reader)
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = fmt.Errorf("GPS device %s closed the connection", d.path)
			}
			return readable, err
		}
		msg, ok := parseLine(line)
		if !ok {
			continue
		}
		if !readable {
			readable = true
			logging.LogInfo(deviceHandlerModuleName, "GPS device sends data: "+d.path)
		}
		d.mu.Lock()
		d.warned = ""
		d.lastData = d.now()
		if msg != nil {
			d.position = msg
			d.positionAt = d.lastData
		}
		d.mu.Unlock()
		if msg != nil && msg.IsValid() && first {
			first = false
			d.announce()
		}
	}
}

// fail records why the device cannot be read. It logs a warning for a new reason only.
func (d *DeviceHandler) fail(err error) {
	d.mu.Lock()
	known := d.warned == err.Error()
	d.warned = err.Error()
	neverOpened := d.openedAt.IsZero()
	d.lastErr = err
	d.mu.Unlock()

	if known {
		logging.LogDebug(deviceHandlerModuleName, fmt.Sprintf("GPS device still cannot be read: %v", err))
		return
	}
	logging.LogWarn(deviceHandlerModuleName, fmt.Sprintf("GPS device cannot be read, trying again: %v", err))
	if neverOpened {
		d.announce()
	}
}

func (d *DeviceHandler) announce() {
	select {
	case d.news <- struct{}{}:
	default:
	}
}

// readLine returns the next line. A line that is too long is skipped.
func readLine(reader *bufio.Reader) (string, error) {
	tooLong := false
	for {
		part, err := reader.ReadSlice('\n')
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			tooLong = true
		case err != nil:
			return "", err
		case tooLong:
			tooLong = false
		default:
			return string(part), nil
		}
	}
}

// parseLine reports whether the line holds an NMEA sentence with a correct checksum.
// The message is nil for a sentence without a position. Other data in front of the
// sentence, such as a binary message of the receiver, is ignored.
func parseLine(line string) (nmea.Message, bool) {
	start := strings.LastIndexByte(line, '$')
	if start < 0 {
		return nil, false
	}
	msg, err := nmea.Parse(line[start:])
	if errors.Is(err, nmea.ErrInvalidChecksum) {
		return nil, false
	}
	if err != nil {
		return nil, true
	}
	return msg, true
}
