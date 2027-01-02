package gps

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/config"
	"github.com/eclipse-iofog/edgelet/internal/utils"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
)

const (
	moduleName = "GPS Manager"

	// maxScanFrequency is ten years. More seconds can be too many for a time.Duration.
	maxScanFrequency = 10 * 365 * 24 * 3600
)

// Mode represents the GPS mode
type Mode string

const (
	ModeAuto    Mode = "AUTO"
	ModeDynamic Mode = "DYNAMIC"
	ModeManual  Mode = "MANUAL"
	ModeOff     Mode = "OFF"
)

var errNoDevice = errors.New("GPS device not configured")

// Manager manages GPS functionality. Each set of GPS settings gets a session of its own.
type Manager struct {
	status *Status
	config *config.Config

	mu        sync.Mutex
	isRunning bool
	session   *session

	positionFile positionFile
}

// settings are the GPS settings that a session works with.
type settings struct {
	configMode    string // as in the configuration
	mode          Mode
	device        string
	scanFrequency int64
}

// session finds the position for one set of settings. One goroutine does all its work.
// Only the current session of the manager may change the status or the coordinates.
type session struct {
	manager  *Manager
	settings settings
	ctx      context.Context
	cancel   context.CancelFunc
	refresh  chan struct{}
	web      *WebHandler
	device   *DeviceHandler // nil when no receiver is read

	// Used by the goroutine only.
	lastFix      string // newest position from the receiver
	deviceFailed bool   // the last update found a fault of the device
}

var (
	instance *Manager
	once     sync.Once
)

// GetInstance returns the singleton GPS Manager instance
func GetInstance() *Manager {
	once.Do(func() {
		instance = newManager(config.GetInstance())
	})
	return instance
}

func newManager(cfg *config.Config) *Manager {
	return &Manager{status: NewStatus(), config: cfg}
}

// Start starts the GPS Manager. It does not wait for the network or the receiver.
func (m *Manager) Start() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.isRunning {
		return nil
	}
	m.isRunning = true
	m.restorePosition()
	m.startSessionLocked()
	logging.LogInfo(moduleName, "GPS Manager started successfully")
	return nil
}

// Stop stops the GPS Manager
func (m *Manager) Stop() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.isRunning {
		return nil
	}
	m.stopSessionLocked()
	m.savePosition(true)
	m.status.SetHealthStatus(HealthStatusOff)
	m.isRunning = false
	logging.LogInfo(moduleName, "GPS Manager stopped successfully")
	return nil
}

// GetName returns the module name
func (m *Manager) GetName() string {
	return moduleName
}

// GetModuleIndex returns the module index
func (m *Manager) GetModuleIndex() int {
	return utils.GPSManager
}

// GetStatus returns the GPS status
func (m *Manager) GetStatus() *Status {
	return m.status
}

// InstanceConfigUpdated handles configuration updates. With the same GPS settings the
// receiver stays open, and the position is stored again, because a reload of the
// configuration can replace it.
func (m *Manager) InstanceConfigUpdated() {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.isRunning {
		return
	}
	if m.session != nil && m.session.settings == m.readSettings() {
		m.session.requestRefresh()
		return
	}
	logging.LogDebug(moduleName, "GPS settings changed")
	m.stopSessionLocked()
	m.startSessionLocked()
}

func (m *Manager) readSettings() settings {
	mode, device, scanFrequency := m.config.GPSSettings()
	return settings{
		configMode:    mode,
		mode:          parseMode(mode),
		device:        strings.TrimSpace(device),
		scanFrequency: scanFrequency,
	}
}

func parseMode(value string) Mode {
	switch mode := Mode(strings.ToUpper(strings.TrimSpace(value))); mode {
	case ModeDynamic, ModeManual, ModeOff:
		return mode
	default:
		return ModeAuto
	}
}

func (m *Manager) startSessionLocked() {
	s := &session{
		manager:  m,
		settings: m.readSettings(),
		refresh:  make(chan struct{}, 1),
		web:      NewWebHandler(),
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	m.session = s
	logging.LogDebug(moduleName, fmt.Sprintf("Starting GPS in mode %s", s.settings.mode))

	switch s.settings.mode {
	case ModeOff:
		m.status.SetHealthStatus(HealthStatusOff)
		return
	case ModeManual:
		m.status.SetHealthStatus(HealthStatusHealthy)
		return
	case ModeDynamic:
		if s.settings.scanFrequency <= 0 {
			logging.LogInfo(moduleName, "GPS scanning disabled (GPSScanFrequency = 0), the GPS device is not read")
			m.status.SetHealthStatus(HealthStatusOff)
			return
		}
		if s.settings.device != "" {
			m.status.SetHealthStatus(HealthStatusNoFix)
			s.device = NewDeviceHandler(s.settings.device)
			s.device.Start()
		}
	case ModeAuto:
		// The first lookup sets the status.
	}
	go s.run()
}

func (m *Manager) stopSessionLocked() {
	s := m.session
	if s == nil {
		return
	}
	m.session = nil
	s.cancel()
	if s.device != nil {
		s.device.Stop()
	}
}

// requestRefresh asks the session to find and store the position now.
func (s *session) requestRefresh() {
	select {
	case s.refresh <- struct{}{}:
	default:
	}
}

func (s *session) run() {
	var news <-chan struct{}
	if s.device != nil {
		news = s.device.news
	}
	var scan <-chan time.Time
	if s.settings.scanFrequency > 0 {
		ticker := time.NewTicker(time.Duration(min(s.settings.scanFrequency, maxScanFrequency)) * time.Second)
		defer ticker.Stop()
		scan = ticker.C
	}

	s.update()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-scan:
		case <-s.refresh:
		case <-news:
		}
		s.update()
	}
}

// update finds the position, stores it and passes a change on to the Controller.
func (s *session) update() {
	defer func() {
		if r := recover(); r != nil {
			logging.LogError(moduleName, "Panic while updating the GPS position", fmt.Errorf("%v", r))
		}
	}()
	var changed bool
	if s.settings.mode == ModeDynamic {
		changed = s.updateFromDevice()
	} else {
		changed = s.updateFromIP(HealthStatusHealthy)
	}
	s.manager.savePosition(false)
	if !changed {
		return
	}
	if err := s.manager.config.TriggerGPSConfigCallback(); err != nil {
		logging.LogError(moduleName, "Failed to post the new GPS coordinates", err)
	}
}

// updateFromDevice takes the newest position of the receiver. A receiver without a fix
// keeps the last position. The IP lookup runs only when the receiver cannot be read.
func (s *session) updateFromDevice() bool {
	position, err := "", errNoDevice
	if s.device != nil {
		position, err = s.device.Position()
	}
	if errors.Is(err, errReceiverStarts) {
		if s.lastFix != "" {
			return s.store(s.lastFix, HealthStatusNoFix)
		}
		return false
	}
	failedBefore := s.deviceFailed
	s.deviceFailed = err != nil && !errors.Is(err, errNoFix)
	switch {
	case err == nil:
		s.lastFix = position
		return s.store(position, HealthStatusHealthy)
	case errors.Is(err, errNoFix):
		if s.lastFix != "" {
			return s.store(s.lastFix, HealthStatusNoFix)
		}
		s.setHealth(HealthStatusNoFix)
		return false
	default:
		if !failedBefore {
			logging.LogWarn(moduleName, fmt.Sprintf("GPS device error, using the IP address for the position: %v", err))
			s.setHealth(HealthStatusDeviceError)
		}
		return s.updateFromIP(HealthStatusDeviceError)
	}
}

// updateFromIP looks the position up by IP address and sets health when that worked.
func (s *session) updateFromIP(health HealthStatus) bool {
	position, err := s.web.Lookup(s.ctx)
	if err != nil {
		if s.ctx.Err() == nil {
			logging.LogError(moduleName, "Error updating the position from the IP address", err)
			s.setHealth(HealthStatusIPError)
		}
		return false
	}
	return s.store(position, health)
}

// store saves the position and the status, unless the settings changed meanwhile. It
// reports whether the stored position is a new one.
func (s *session) store(position string, health HealthStatus) bool {
	s.manager.mu.Lock()
	defer s.manager.mu.Unlock()
	if s.manager.session != s {
		return false
	}
	stored, changed := s.manager.config.StoreGPSPosition(s.settings.configMode, position)
	if !stored {
		// The mode changed. Usually the notice follows, but not after a reload that fails.
		go s.manager.InstanceConfigUpdated()
		return false
	}
	s.manager.setHealthLocked(health)
	return changed
}

// setHealth sets the status, unless the settings changed meanwhile.
func (s *session) setHealth(health HealthStatus) {
	s.manager.mu.Lock()
	defer s.manager.mu.Unlock()
	if s.manager.session == s {
		s.manager.setHealthLocked(health)
	}
}

func (m *Manager) setHealthLocked(health HealthStatus) {
	previous := m.status.GetHealthStatus()
	if previous == health {
		return
	}
	m.status.SetHealthStatus(health)
	switch {
	case health == HealthStatusNoFix:
		logging.LogInfo(moduleName, "GPS no fix; keeping last coordinates")
	case health == HealthStatusHealthy && previous == HealthStatusNoFix:
		logging.LogInfo(moduleName, "GPS fix acquired")
	}
}
