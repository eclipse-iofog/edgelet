package gps

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/config"
)

const ipPlace = "41.01510,28.97950"

type managerTest struct {
	*Manager
	cfg   *config.Config
	posts atomic.Int32
}

func newManagerTest(t *testing.T, mode, device string, scanFrequency int64) *managerTest {
	t.Helper()
	cfg := &config.Config{GPSMode: mode, GPSDevice: device, GPSScanFrequency: scanFrequency, GPSCoordinates: "0,0"}
	cfg.SetConfigPath(filepath.Join(t.TempDir(), "config.yaml"))
	m := &managerTest{Manager: newManager(cfg), cfg: cfg}
	cfg.SetGPSConfigCallback(func() error {
		m.posts.Add(1)
		return nil
	})
	t.Cleanup(func() { _ = m.Stop() })
	return m
}

func (m *managerTest) coordinates() string {
	return m.cfg.GetGPSCoordinates()
}

func (m *managerTest) waitFor(t *testing.T, coordinates string, health HealthStatus) {
	t.Helper()
	waitFor(t, coordinates+" "+string(health), func() bool {
		return m.coordinates() == coordinates && m.status.GetHealthStatus() == health
	})
}

// deviceSession makes a session that reads the fake receiver. Its goroutine does not run,
// the test calls update itself.
func (m *managerTest) deviceSession(t *testing.T, receiver *fakeReceiver) (*session, *fakeClock) {
	t.Helper()
	device, clock := startTestDevice(t, receiver)
	s := &session{
		manager:  m.Manager,
		settings: m.readSettings(),
		ctx:      t.Context(),
		cancel:   func() {},
		refresh:  make(chan struct{}, 1),
		web:      NewWebHandler(),
		device:   device,
	}
	m.session = s
	return s, clock
}

func useIPLookup(t *testing.T, handler http.HandlerFunc) *atomic.Int32 {
	t.Helper()
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		handler(w, r)
	}))
	original := ipAPIURL
	ipAPIURL = server.URL
	t.Cleanup(func() {
		ipAPIURL = original
		server.Close()
	})
	return &hits
}

func answerIPPlace(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"latitude":"41.01510","longitude":"28.97950"}`)
}

func TestParseMode(t *testing.T) {
	for value, want := range map[string]Mode{
		"manual": ModeManual, " DyNaMiC ": ModeDynamic, "off": ModeOff, "AUTO": ModeAuto, "": ModeAuto, "other": ModeAuto,
	} {
		if got := parseMode(value); got != want {
			t.Errorf("parseMode(%q) = %s, want %s", value, got, want)
		}
	}
}

func TestManager_AutoPostsTheFirstLookupOnce(t *testing.T) {
	hits := useIPLookup(t, answerIPPlace)
	m := newManagerTest(t, "auto", "", 1)
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	m.waitFor(t, ipPlace, HealthStatusHealthy)
	waitFor(t, "a second lookup", func() bool { return hits.Load() >= 2 })
	if got := m.posts.Load(); got != 1 {
		t.Fatalf("posts %d, want 1 for a position that did not change", got)
	}
}

func TestManager_AutoKeepsThePositionWhenTheLookupFails(t *testing.T) {
	useIPLookup(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	m := newManagerTest(t, "auto", "", 0)
	m.cfg.GPSCoordinates = "1.00000,2.00000"
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	m.waitFor(t, "1.00000,2.00000", HealthStatusIPError)
	if got := m.posts.Load(); got != 0 {
		t.Fatalf("posts %d, want 0", got)
	}
}

func TestManager_StatusWithoutCollection(t *testing.T) {
	tests := []struct {
		name          string
		mode          string
		scanFrequency int64
		want          HealthStatus
	}{
		{"off", "off", 60, HealthStatusOff},
		{"manual", "manual", 60, HealthStatusHealthy},
		{"dynamic without scans", "dynamic", 0, HealthStatusOff},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hits := useIPLookup(t, answerIPPlace)
			m := newManagerTest(t, tt.mode, "/dev/does-not-exist", tt.scanFrequency)
			if err := m.Start(); err != nil {
				t.Fatal(err)
			}
			time.Sleep(settleDelay)
			if got := m.status.GetHealthStatus(); got != tt.want {
				t.Fatalf("status %s, want %s", got, tt.want)
			}
			if hits.Load() != 0 || m.coordinates() != "0,0" {
				t.Fatalf("lookups %d, coordinates %s", hits.Load(), m.coordinates())
			}
		})
	}
}

func TestManager_MissingDeviceUsesTheIPAddressAtOnce(t *testing.T) {
	for _, device := range []string{"", "/dev/does-not-exist"} {
		t.Run("device "+device, func(t *testing.T) {
			useIPLookup(t, answerIPPlace)
			m := newManagerTest(t, "dynamic", device, 3600)
			if err := m.Start(); err != nil {
				t.Fatal(err)
			}
			m.waitFor(t, ipPlace, HealthStatusDeviceError)
			waitFor(t, "one post", func() bool { return m.posts.Load() == 1 })
		})
	}
}

// A lookup that is still running must not replace coordinates that were set by hand.
func TestManager_LateLookupDoesNotReplaceManualCoordinates(t *testing.T) {
	release := make(chan struct{})
	hits := useIPLookup(t, func(w http.ResponseWriter, r *http.Request) {
		<-release
		answerIPPlace(w, r)
	})
	// The cleanup of the server waits for its handlers, so this one has to run first.
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})

	m := newManagerTest(t, "auto", "", 0)
	s := &session{manager: m.Manager, settings: m.readSettings(), ctx: t.Context(), web: NewWebHandler()}
	m.session = s
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.update()
	}()
	waitFor(t, "a lookup", func() bool { return hits.Load() == 1 })

	// The configuration has changed, the GPS Manager does not know it yet.
	if failed := m.cfg.SetConfig(map[string]any{"gps": "manual", "gpsc": "10,10"}); len(failed) != 0 {
		t.Fatalf("SetConfig: %v", failed)
	}
	manual := m.coordinates()
	close(release)
	<-done
	if got := m.coordinates(); got != manual {
		t.Fatalf("coordinates %s, want the manual ones %s", got, manual)
	}
	if got := m.posts.Load(); got != 0 {
		t.Fatalf("posts %d, want 0", got)
	}
}

func TestManager_OldSessionChangesNothing(t *testing.T) {
	m := newManagerTest(t, "auto", "", 0)
	old := &session{manager: m.Manager, settings: m.readSettings()}
	m.session = &session{manager: m.Manager, settings: m.readSettings()}
	if old.store(ipPlace, HealthStatusHealthy) {
		t.Fatal("the old session stored a position")
	}
	old.setHealth(HealthStatusIPError)
	if m.coordinates() != "0,0" || m.status.GetHealthStatus() != HealthStatusOff {
		t.Fatalf("coordinates %s, status %s", m.coordinates(), m.status.GetHealthStatus())
	}
	m.session = nil
}

func TestManager_DeviceUpdates(t *testing.T) {
	hits := useIPLookup(t, answerIPPlace)
	m := newManagerTest(t, "dynamic", "/dev/test-receiver", 60)
	m.cfg.GPSCoordinates = "1.00000,2.00000"
	receiver := newFakeReceiver()
	s, clock := m.deviceSession(t, receiver)
	receiver.waitOpen(t)

	expect := func(step, coordinates string, health HealthStatus, lookups, posts int32) {
		t.Helper()
		s.update()
		if m.coordinates() != coordinates || m.status.GetHealthStatus() != health ||
			hits.Load() != lookups || m.posts.Load() != posts {
			t.Fatalf("%s: coordinates %s, status %s, lookups %d, posts %d",
				step, m.coordinates(), m.status.GetHealthStatus(), hits.Load(), m.posts.Load())
		}
	}

	receiver.send(t, voidRMC)
	waitError(t, s.device, errNoFix)
	expect("no fix yet", "1.00000,2.00000", HealthStatusNoFix, 0, 0)

	receiver.send(t, fixA)
	waitPosition(t, s.device, fixAPlace)
	expect("first fix", fixAPlace, HealthStatusHealthy, 0, 1)
	expect("same place", fixAPlace, HealthStatusHealthy, 0, 1)

	receiver.send(t, voidRMC)
	waitError(t, s.device, errNoFix)
	expect("fix lost", fixAPlace, HealthStatusNoFix, 0, 1)
	// A reload of the configuration puts the stored coordinates of the file back.
	m.cfg.GPSCoordinates = "0,0"
	expect("fix lost, after a reload", fixAPlace, HealthStatusNoFix, 0, 2)

	clock.advance(receiverSilentLimit + time.Second)
	expect("silent", ipPlace, HealthStatusDeviceError, 1, 3)
	expect("still silent", ipPlace, HealthStatusDeviceError, 2, 3)

	receiver.send(t, fixB)
	waitPosition(t, s.device, fixBPlace)
	expect("receiver is back", fixBPlace, HealthStatusHealthy, 2, 4)

	clock.advance(receiverSilentLimit + time.Second)
	s.device.mu.Lock()
	s.device.openedAt = clock.now()
	s.device.mu.Unlock()
	m.cfg.GPSCoordinates = "0,0"
	expect("opened again, after a reload", fixBPlace, HealthStatusNoFix, 2, 5)
}

// A reload that fails later on has changed the settings already, without a notice.
func TestManager_ChangedModeWithoutNotice(t *testing.T) {
	useIPLookup(t, answerIPPlace)
	m := newManagerTest(t, "dynamic", "/dev/does-not-exist", 1)
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	m.waitFor(t, ipPlace, HealthStatusDeviceError)
	if failed := m.cfg.SetConfig(map[string]any{"gps": "auto", "gpsc": "1,1"}); len(failed) != 0 {
		t.Fatalf("SetConfig: %v", failed)
	}
	m.waitFor(t, ipPlace, HealthStatusHealthy)
}

func TestManager_VeryLongScanInterval(t *testing.T) {
	useIPLookup(t, answerIPPlace)
	m := newManagerTest(t, "auto", "", 1<<62)
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	m.waitFor(t, ipPlace, HealthStatusHealthy)
}

func TestManager_ReloadKeepsTheSession(t *testing.T) {
	hits := useIPLookup(t, answerIPPlace)
	m := newManagerTest(t, "auto", "", 0)

	m.InstanceConfigUpdated()
	if m.session != nil {
		t.Fatal("a reload started the GPS Manager before Start")
	}
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	m.waitFor(t, ipPlace, HealthStatusHealthy)
	first := m.session

	before := hits.Load()
	m.InstanceConfigUpdated()
	waitFor(t, "a lookup after the reload", func() bool { return hits.Load() > before })
	if m.session != first {
		t.Fatal("a reload with the same settings started a new session")
	}

	if failed := m.cfg.SetConfig(map[string]any{"gps": "manual"}); len(failed) != 0 {
		t.Fatalf("SetConfig: %v", failed)
	}
	m.InstanceConfigUpdated()
	if m.session == first || first.ctx.Err() == nil {
		t.Fatal("the old session goes on after a change of the mode")
	}
	if got := m.status.GetHealthStatus(); got != HealthStatusHealthy {
		t.Fatalf("status %s, want HEALTHY", got)
	}
}

func TestManager_FailedPostKeepsThePosition(t *testing.T) {
	useIPLookup(t, answerIPPlace)
	m := newManagerTest(t, "auto", "", 0)
	m.cfg.SetGPSConfigCallback(func() error { return errors.New("controller not reachable") })
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	m.waitFor(t, ipPlace, HealthStatusHealthy)
}
