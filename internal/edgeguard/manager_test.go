package edgeguard

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/auth"
	"github.com/eclipse-iofog/edgelet/internal/config"
	"github.com/eclipse-iofog/edgelet/internal/fieldagent"
	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/statusreporter"
	"github.com/eclipse-iofog/edgelet/internal/store"
)

// fakeAgent records what Edge Guard asks of the field agent.
type fakeAgent struct {
	onPost       func()
	mu           sync.Mutex
	cfg          *config.Config
	offlinePosts int // this many posts fail first
	deprovision  error
	calls        []string
	warning      string
}

func (a *fakeAgent) PostStatus() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.onPost != nil {
		a.onPost()
	}
	if a.offlinePosts > 0 {
		a.offlinePosts--
		a.calls = append(a.calls, "offline")
		return false
	}
	a.calls = append(a.calls, "warning")
	a.warning = statusreporter.GetInstance().GetSupervisorStatus().WarningMessage
	return true
}

func (a *fakeAgent) Deprovision(clearCredentials bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, "deprovision")
	if clearCredentials {
		return errors.New("the Controller must be told")
	}
	if a.deprovision == nil {
		a.cfg.IOFogUUID = ""
	}
	return a.deprovision
}

func (a *fakeAgent) called() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return strings.Join(a.calls, " ")
}

// managerTest is a provisioned node with readings that the test sets.
type managerTest struct {
	*Manager
	t     *testing.T
	agent *fakeAgent

	mu       sync.Mutex
	readings []FingerprintPayload // the last one repeats
	reads    int
}

func newManagerTest(t *testing.T) *managerTest {
	t.Helper()
	_, privateKey, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	key, err := json.Marshal(map[string]string{
		"kty": "OKP", "crv": "Ed25519",
		"d": base64.RawURLEncoding.EncodeToString(privateKey.Seed()),
		"x": base64.RawURLEncoding.EncodeToString(privateKey.Public().(ed25519.PublicKey)),
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.GetInstance()
	uuid, previousKey, frequency := cfg.IOFogUUID, cfg.PrivateKey, cfg.EdgeGuardFrequency
	cfg.IOFogUUID, cfg.PrivateKey, cfg.EdgeGuardFrequency = "agent-1", base64.StdEncoding.EncodeToString(key), 3600
	auth.GetJWTManager().Reset()

	db := store.GetInstance()
	_ = db.Close()
	if err := db.Open(t.TempDir()); err != nil {
		t.Fatalf("open sqlite: %v", err)
	}

	m := &managerTest{t: t, agent: &fakeAgent{cfg: cfg}, readings: []FingerprintPayload{testFingerprint()}}
	m.Manager = newManager(cfg, m.agent)
	m.readHardware = func(context.Context) FingerprintPayload {
		m.mu.Lock()
		defer m.mu.Unlock()
		reading := m.readings[min(m.reads, len(m.readings)-1)]
		m.reads++
		return reading
	}
	m.confirmDelay, m.warningDelay, m.warningLimit = time.Millisecond, time.Millisecond, 20*time.Millisecond
	m.pollDelay = time.Millisecond
	t.Cleanup(func() {
		_ = m.Stop()
		if m.done != nil {
			<-m.done
		}
		_ = db.Close()
		cfg.IOFogUUID, cfg.PrivateKey, cfg.EdgeGuardFrequency = uuid, previousKey, frequency
		auth.GetJWTManager().Reset()
		statusreporter.GetInstance().UpdateSupervisorStatus(func(status *models.SupervisorStatus) {
			status.SetWarningMessage("")
		})
	})
	return m
}

func (m *managerTest) read(readings ...FingerprintPayload) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.readings, m.reads = readings, 0
}

func (m *managerTest) readCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reads
}

func (m *managerTest) mustCheck() {
	m.t.Helper()
	if err := m.check(m.t.Context()); err != nil {
		m.t.Fatalf("check: %v", err)
	}
}

func (m *managerTest) stored() string {
	m.t.Helper()
	token, _, err := store.GetInstance().GetEdgeGuardSignature()
	if err != nil {
		m.t.Fatal(err)
	}
	return token
}

func (m *managerTest) waitFor(what string, done func() bool) {
	m.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			m.t.Fatalf("timeout: %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func withUSB(devices ...string) FingerprintPayload {
	payload := testFingerprint()
	payload.USBDevices = nil
	for _, device := range devices {
		payload.USBDevices = append(payload.USBDevices, USBDeviceIdentity{BusPath: device, VendorID: "05ac", ProductID: "1"})
	}
	return payload
}

func unreadable(sections ...string) FingerprintPayload {
	payload := testFingerprint()
	payload.Unreadable = sections
	return payload
}

func TestCheck_SameHardwareWritesNothing(t *testing.T) {
	m := newManagerTest(t)
	m.mustCheck()
	first := m.stored()
	if first == "" {
		t.Fatal("the first check stored no baseline")
	}
	m.mustCheck()
	m.mustCheck()
	if m.stored() != first {
		t.Fatal("a check without a change wrote the baseline again")
	}
	if got := m.agent.called(); got != "" {
		t.Fatalf("calls %q, want none", got)
	}
}

func TestCheck_ReadingsThatAreNoHardwareChange(t *testing.T) {
	same := testFingerprint()
	for name, readings := range map[string][]FingerprintPayload{
		"device reconnects":                 {withUSB(), same},
		"comes back at the last reading":    {withUSB(), withUSB(), withUSB(), same},
		"cannot be read for a moment":       {unreadable(sectionUSB), same},
		"cannot be read at all":             {unreadable(sectionUSB, sectionCPU)},
		"another section in each reading":   {unreadable(sectionCPU), unreadable(sectionCPU), unreadable(sectionCPU), withUSB()},
		"differs, then cannot be read long": {withUSB(), unreadable(sectionUSB)},
		"cannot be read, then is missing":   {unreadable(sectionUSB), unreadable(sectionUSB), unreadable(sectionUSB), withUSB()},
		"differs with a reading between":    {withUSB(), unreadable(sectionUSB), withUSB()},
	} {
		t.Run(name, func(t *testing.T) {
			m := newManagerTest(t)
			m.mustCheck()
			baseline := m.stored()
			m.read(readings...)
			m.mustCheck()
			if got := m.agent.called(); got != "" {
				t.Fatalf("calls %q, want none", got)
			}
			if m.stored() != baseline {
				t.Fatal("the baseline changed")
			}
		})
	}
}

func TestCheck_ConfirmedChangeWarnsThenDeprovisions(t *testing.T) {
	m := newManagerTest(t)
	m.mustCheck()
	m.read(withUSB("1-1"), withUSB("1-1", "1-2"), withUSB("1-2"))
	m.mustCheck()
	if got := m.agent.called(); got != "warning deprovision" {
		t.Fatalf("calls %q", got)
	}
	if got, want := m.readCount(), confirmations+1; got != want {
		t.Fatalf("%d readings, want %d", got, want)
	}
	if m.agent.warning != "HW signature changed: usbDevices" {
		t.Fatalf("warning %q", m.agent.warning)
	}
	if m.stored() != "" {
		t.Fatal("the baseline is still there")
	}
}

func TestCheck_WarningWaitsForTheController(t *testing.T) {
	m := newManagerTest(t)
	m.mustCheck()
	m.read(withUSB())
	m.agent.offlinePosts = 2
	m.mustCheck()
	if got := m.agent.called(); got != "offline offline warning deprovision" {
		t.Fatalf("calls %q", got)
	}
}

func TestCheck_OfflineNodeIsDeprovisionedAfterTheLimit(t *testing.T) {
	m := newManagerTest(t)
	m.mustCheck()
	m.read(withUSB())
	m.agent.offlinePosts = 1 << 30
	m.mustCheck()
	if got := m.agent.called(); !strings.HasSuffix(got, "offline deprovision") {
		t.Fatalf("calls %q", got)
	}
}

// A node that is provisioned again can keep its UUID.
func TestCheck_ProvisionedAgainDuringTheAlarm(t *testing.T) {
	m := newManagerTest(t)
	m.mustCheck()
	m.read(withUSB())
	m.agent.offlinePosts = 1
	m.agent.onPost = func() {
		if err := store.GetInstance().DeleteEdgeGuardSignature(); err != nil {
			t.Error(err)
		}
	}
	m.mustCheck()
	if got := m.agent.called(); got != "offline warning" {
		t.Fatalf("calls %q", got)
	}
	if got := statusreporter.GetInstance().GetSupervisorStatus().WarningMessage; got != "" {
		t.Fatalf("warning %q", got)
	}
}

func TestCheck_BaselineDeletedDuringTheCheck(t *testing.T) {
	m := newManagerTest(t)
	m.mustCheck()
	m.read(withUSB())
	read := m.readHardware
	m.readHardware = func(ctx context.Context) FingerprintPayload {
		if m.readCount() == 2 {
			if err := store.GetInstance().DeleteEdgeGuardSignature(); err != nil {
				t.Error(err)
			}
		}
		return read(ctx)
	}
	m.mustCheck()
	if got, want := m.readCount(), 2+confirmations+1; got != want {
		t.Fatalf("%d readings, want %d", got, want)
	}
	if got := m.agent.called(); got != "" || m.stored() == "" {
		t.Fatalf("calls %q, baseline %q", got, m.stored())
	}
}

func TestCheck_TurnedOffDuringTheAlarm(t *testing.T) {
	m := newManagerTest(t)
	m.mustCheck()
	m.read(withUSB())
	m.agent.offlinePosts = 1 << 30
	m.warningLimit = time.Minute
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- m.check(ctx) }()
	m.waitFor("a post", func() bool { return m.agent.called() != "" })
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := m.agent.called(); strings.Contains(got, "deprovision") {
		t.Fatalf("calls %q", got)
	}
	if got := statusreporter.GetInstance().GetSupervisorStatus().WarningMessage; got != "" {
		t.Fatalf("warning %q is still there", got)
	}
}

func TestCheck_FailedDeprovisionKeepsTheBaseline(t *testing.T) {
	m := newManagerTest(t)
	m.mustCheck()
	baseline := m.stored()
	m.read(withUSB())
	m.agent.deprovision = errors.New("provisioning in progress")
	m.mustCheck()
	if m.stored() != baseline {
		t.Fatal("the baseline of a provisioned node is gone")
	}
	m.agent.deprovision = nil
	m.mustCheck()
	if m.stored() != "" {
		t.Fatal("the baseline is still there after the deprovision")
	}
}

// The real field agent refuses a deprovision while a provisioning runs.
func TestCheck_RealAgentDuringProvisioning(t *testing.T) {
	m := newManagerTest(t)
	m.mustCheck()
	baseline := m.stored()
	m.Manager.agent = fieldagent.GetInstance()
	release := fieldagent.HoldProvisioningForTest(time.Millisecond)
	defer release()
	m.read(withUSB())
	m.mustCheck()
	if m.stored() != baseline {
		t.Fatal("the baseline of a provisioned node is gone")
	}
}

// A new fingerprint format must not deprovision the nodes at an upgrade.
func TestCheck_BaselineOfAnotherVersionIsReplaced(t *testing.T) {
	m := newManagerTest(t)
	other, err := auth.GetJWTManager().GenerateEdgeGuardJWT(fingerprintSchema+1, json.RawMessage(`{"system":{"uuid":"x"}}`), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for name, token := range map[string]string{
		"hash only, v1.2.0 candidates and earlier": "eyJhbGciOiJFZERTQSIsInR5cCI6IkpXVCJ9.eyJoYXNoIjoiYWJjIiwibGlua3MiOltdfQ.c2ln",
		"another schema": other,
		"not a token":    "baseline",
	} {
		t.Run(name, func(t *testing.T) {
			if err := store.GetInstance().UpsertEdgeGuardSignature(token); err != nil {
				t.Fatal(err)
			}
			m.mustCheck()
			if got := m.agent.called(); got != "" {
				t.Fatalf("calls %q, want none", got)
			}
			if m.stored() == token {
				t.Fatal("the old baseline is still there")
			}
		})
	}
}

func TestCheck_SectionThatWasUnreadableJoinsTheBaseline(t *testing.T) {
	m := newManagerTest(t)
	without := withUSB()
	without.Unreadable = []string{sectionUSB}
	m.read(without)
	m.mustCheck()
	if got, want := m.readCount(), confirmations+1; got != want {
		t.Fatalf("%d readings for the baseline, want %d", got, want)
	}
	m.read(withUSB(), testFingerprint()) // a device is missing in the first good reading
	m.mustCheck()
	m.read(withUSB())
	m.mustCheck()
	if got := m.agent.called(); got != "warning deprovision" {
		t.Fatalf("calls %q, want the change to be found once the section is known", got)
	}
}

// The first check of a new version can run while the system still starts.
func TestCheck_FirstBaselineWaitsForDevicesAndLinks(t *testing.T) {
	m := newManagerTest(t)
	starting := withUSB()
	starting.PrimaryNICs = []NICIdentity{{Name: "eth0", MAC: "aa:bb:cc:dd:ee:ff", LinkState: "0"}}
	flapping := testFingerprint()
	flapping.PrimaryNICs = starting.PrimaryNICs
	m.read(starting, testFingerprint(), testFingerprint(), starting, flapping)
	m.mustCheck()
	m.read(testFingerprint())
	m.mustCheck()
	if got := m.agent.called(); got != "" {
		t.Fatalf("calls %q, want none", got)
	}
}

func TestCheck_DatabaseErrorIsNotAChange(t *testing.T) {
	m := newManagerTest(t)
	m.mustCheck()
	_ = store.GetInstance().Close()
	m.read(withUSB())
	if err := m.check(t.Context()); err == nil {
		t.Fatal("expected an error")
	}
	if got := m.agent.called(); got != "" {
		t.Fatalf("calls %q, want none", got)
	}
}

func TestManager_StartsWhenTheNodeIsProvisioned(t *testing.T) {
	m := newManagerTest(t)
	uuid, key := m.config.IOFogUUID, m.config.PrivateKey
	m.config.IOFogUUID, m.config.PrivateKey = "", ""
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if m.readCount() != 0 || m.stored() != "" || m.config.EdgeGuardFrequency != 3600 {
		t.Fatalf("readings %d, baseline %q, frequency %d", m.readCount(), m.stored(), m.config.EdgeGuardFrequency)
	}

	m.config.SetIOFogUUID(uuid) // without a notice
	m.config.SetPrivateKey(key)
	m.waitFor("a baseline", func() bool { return m.stored() != "" })

	// Provisioned again: the field agent has deleted the baseline.
	if err := store.GetInstance().DeleteEdgeGuardSignature(); err != nil {
		t.Fatal(err)
	}
	m.config.SetIOFogUUID("agent-2")
	m.waitFor("a baseline of the new node", func() bool { return m.stored() != "" })
}

// The configuration has no key for a moment while it is loaded again.
func TestCheck_GoesOnDuringAReload(t *testing.T) {
	m := newManagerTest(t)
	db := store.GetInstance()
	if err := db.UpsertAgentPrivateKey(m.config.PrivateKey); err != nil {
		t.Fatal(err)
	}
	read := m.readHardware
	m.readHardware = func(ctx context.Context) FingerprintPayload {
		m.config.SetPrivateKey("")
		return read(ctx)
	}
	m.mustCheck()
	if m.stored() == "" {
		t.Fatal("no baseline")
	}
}

func TestManager_VeryLongInterval(t *testing.T) {
	m := newManagerTest(t)
	m.config.EdgeGuardFrequency = 1 << 62
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	m.waitFor("a baseline", func() bool { return m.stored() != "" })
}

func TestManager_ConfigUpdates(t *testing.T) {
	m := newManagerTest(t)
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	m.waitFor("a baseline", func() bool { return m.stored() != "" })
	first := m.stored()

	done := m.done
	m.InstanceConfigUpdated()
	if m.done != done {
		t.Fatal("an update without a change started a new worker")
	}

	reads := m.readCount()
	m.config.EdgeGuardFrequency = 60
	m.InstanceConfigUpdated()
	m.waitFor("a check", func() bool { return m.readCount() > reads })
	if m.stored() != first {
		t.Fatal("another interval replaced the baseline")
	}

	m.config.EdgeGuardFrequency = 0
	m.InstanceConfigUpdated()
	if m.stored() != "" {
		t.Fatal("the baseline is still there after turning off")
	}
	<-m.done

	// Off and on accepts the new hardware.
	m.read(withUSB())
	m.config.EdgeGuardFrequency = 3600
	m.InstanceConfigUpdated()
	m.waitFor("a new baseline", func() bool { return m.stored() != "" })
	if got := m.agent.called(); got != "" {
		t.Fatalf("calls %q, want none", got)
	}
}

func TestManager_ChecksAtTheInterval(t *testing.T) {
	m := newManagerTest(t)
	m.config.EdgeGuardFrequency = 1
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	m.waitFor("a baseline", func() bool { return m.stored() != "" })
	m.read(withUSB())
	m.waitFor("the alarm", func() bool { return m.agent.called() == "warning deprovision" })
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-m.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the worker goes on after Stop")
	}
}
