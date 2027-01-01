package edgeguard

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/auth"
	"github.com/eclipse-iofog/edgelet/internal/config"
	"github.com/eclipse-iofog/edgelet/internal/fieldagent"
	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/statusreporter"
	"github.com/eclipse-iofog/edgelet/internal/store"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
	"github.com/shirou/gopsutil/v4/cpu"
)

const (
	moduleName = "Edge Guard Manager"

	// A difference has to be there in the first reading and this many more.
	confirmations = 3
	confirmDelay  = 20 * time.Second

	// How long a confirmed change waits for the Controller to get the warning. The
	// credentials that the warning needs are gone after the deprovision.
	warningLimit = 2 * time.Minute
	warningDelay = 5 * time.Second

	baselineTTL = 10 * time.Minute

	// How soon a provisioning is noticed.
	pollDelay = 5 * time.Second

	// maxFrequency is ten years. More seconds can be too many for a time.Duration.
	maxFrequency = 10 * 365 * 24 * 3600

	// The Controller looks for this text.
	hardwareWarning = "HW signature changed"
)

// Manager checks at an interval that the node still runs on the same hardware.
type Manager struct {
	config *config.Config
	agent  nodeAgent
	// readHardware returns the normalized fingerprint of the hardware.
	readHardware func(ctx context.Context) FingerprintPayload
	confirmDelay time.Duration
	warningLimit time.Duration
	warningDelay time.Duration
	pollDelay    time.Duration

	mu        sync.Mutex
	running   bool
	frequency int64              // what the worker works with, 0 without one
	cancel    context.CancelFunc // ends the worker, nil without one
	done      chan struct{}      // closed when the worker has ended

	// Used by the worker only.
	observedLinks map[string]string
}

// nodeAgent is the part of the field agent that Edge Guard needs.
type nodeAgent interface {
	PostStatus() bool
	Deprovision(clearCredentials bool) error
}

var (
	instance *Manager
	once     sync.Once
)

// GetInstance returns the singleton Edge Guard Manager instance
func GetInstance() *Manager {
	once.Do(func() {
		instance = newManager(config.GetInstance(), fieldagent.GetInstance())
	})
	return instance
}

func newManager(cfg *config.Config, agent nodeAgent) *Manager {
	return &Manager{
		config:       cfg,
		agent:        agent,
		readHardware: collectFingerprint,
		confirmDelay: confirmDelay,
		warningLimit: warningLimit,
		warningDelay: warningDelay,
		pollDelay:    pollDelay,
	}
}

// Start starts the Edge Guard Manager. The checks run in the background.
func (m *Manager) Start() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.running {
		return nil
	}
	m.running = true
	m.applyLocked(m.config.EdgeGuardFrequency)
	return nil
}

// Stop stops the Edge Guard Manager
func (m *Manager) Stop() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.running = false
	m.stopWorkerLocked()
	logging.LogInfo(moduleName, "Edge Guard Manager stopped")
	return nil
}

// InstanceConfigUpdated handles configuration updates
func (m *Manager) InstanceConfigUpdated() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.running {
		return
	}
	frequency := max(m.config.EdgeGuardFrequency, 0)
	if frequency == m.frequency {
		return
	}
	if m.frequency == 0 {
		// Turning Edge Guard on accepts the hardware as it is now.
		if err := store.GetInstance().DeleteEdgeGuardSignature(); err != nil {
			logging.LogError(moduleName, "Failed to reset the Edge Guard baseline before enabling", err)
			return
		}
	}
	m.applyLocked(frequency)
}

// GetName returns the module name
func (m *Manager) GetName() string {
	return moduleName
}

// GetModuleIndex returns the module index (Edge Guard Manager doesn't have a specific index)
func (m *Manager) GetModuleIndex() int {
	return -1 // Edge Guard Manager is not tracked in status
}

// applyLocked replaces the worker by one that checks every frequency seconds.
func (m *Manager) applyLocked(frequency int64) {
	m.stopWorkerLocked()
	m.frequency = max(frequency, 0)
	if m.frequency == 0 {
		if err := store.GetInstance().DeleteEdgeGuardSignature(); err != nil {
			logging.LogError(moduleName, "Failed to delete the Edge Guard baseline while disabled", err)
		}
		logging.LogInfo(moduleName, "Edge Guard disabled (frequency = 0)")
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	previous := m.done
	done := make(chan struct{})
	m.done = done
	interval := time.Duration(min(m.frequency, maxFrequency)) * time.Second
	go func() {
		defer close(done)
		if previous != nil {
			<-previous // one worker at a time
		}
		m.work(ctx, interval)
	}()
	logging.LogInfo(moduleName, fmt.Sprintf("Edge Guard enabled, checks every %d seconds while the node is provisioned", m.frequency))
}

// stopWorkerLocked ends the worker and does not wait for it, because the worker itself can
// cause a configuration update when it deprovisions the node.
func (m *Manager) stopWorkerLocked() {
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
}

// nodeIdentity changes with each provisioning.
type nodeIdentity struct {
	uuid, key string
}

// work checks at once, at the interval, and soon after the node was provisioned.
func (m *Manager) work(ctx context.Context, interval time.Duration) {
	var (
		checked nodeIdentity
		next    time.Time
	)
	for {
		var node nodeIdentity
		node.uuid, node.key = m.config.NodeIdentity()
		// The key is empty for a moment while the configuration is loaded again.
		if node.uuid != "" && node.key != "" && (node != checked || !time.Now().Before(next)) {
			checked, next = node, time.Now().Add(interval)
			m.runCheck(ctx)
		}
		if !sleep(ctx, min(m.pollDelay, interval)) {
			return
		}
	}
}

func (m *Manager) runCheck(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			logging.LogError(moduleName, "Panic in the Edge Guard check", fmt.Errorf("%v", r))
		}
	}()
	if err := m.check(ctx); err != nil && ctx.Err() == nil {
		logging.LogError(moduleName, "Edge Guard check failed", err)
	}
}

// check compares the hardware with the baseline. It acts only on a section that differs in
// every reading. A section that cannot be read is no difference.
func (m *Manager) check(ctx context.Context) error {
	var (
		suspects []string            // the sections that differed in all readings so far
		first    *FingerprintPayload // the last reading for a first baseline
		joining  *FingerprintPayload // the last reading for a more complete baseline
		begin    int                 // the first reading without a baseline
	)
	for reading := 0; ; reading++ {
		if uuid, _ := m.config.NodeIdentity(); uuid == "" {
			return nil
		}
		live := m.readHardware(ctx)
		// Read each time: a new provisioning removes the baseline.
		baseline, found, err := m.loadBaseline()
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !found {
			// Right after a start, devices and links can still be missing. So this takes as
			// long as a confirmation, and goes on until two readings in a row are the same.
			if first == nil {
				begin = reading
			}
			stable := settle(first, &live)
			if reading-begin >= confirmations && stable {
				return m.storeFirstBaseline(live)
			}
			if reading-begin == confirmations {
				logging.LogWarn(moduleName, "The hardware readings are not stable, Edge Guard waits with the baseline")
			}
			first = &live
			if !sleep(ctx, m.confirmDelay) {
				return ctx.Err()
			}
			continue
		}

		result, err := compareFingerprints(baseline, live)
		if err != nil {
			return err
		}
		last := reading >= confirmations
		changed := sectionNames(result.changes)
		if reading == 0 {
			suspects = changed
		}
		suspects = slices.DeleteFunc(slices.Clone(suspects), func(section string) bool {
			return !slices.Contains(changed, section)
		})
		joined := result.updated == nil
		if result.updated != nil {
			joined = settle(joining, result.updated)
			joining = result.updated
		}

		if len(changed) == 0 && ((len(result.unread) == 0 && joined) || last) {
			if len(result.unread) > 0 {
				logging.LogWarn(moduleName, "Edge Guard could not read and did not check: "+strings.Join(result.unread, ", "))
			}
			m.logDownwardLinks(baseline.PrimaryNICs, live.PrimaryNICs)
			if result.updated != nil && joined {
				return m.storeBaseline(*result.updated)
			}
			return nil
		}
		if last {
			confirmed := slices.DeleteFunc(result.changes, func(change hardwareChange) bool {
				return !slices.Contains(suspects, change.section)
			})
			if len(confirmed) > 0 {
				m.handleHardwareChange(ctx, confirmed)
			} else {
				logging.LogWarn(moduleName, "The hardware readings are not stable, Edge Guard checks again at the next interval")
			}
			return nil
		}
		if reading == 0 && len(changed)+len(result.unread) > 0 {
			logging.LogWarn(moduleName, "Edge Guard got another reading than in the baseline, checking again: "+
				strings.Join(append(changed, result.unread...), ", "))
		}
		if !sleep(ctx, m.confirmDelay) {
			return ctx.Err()
		}
	}
}

// settle reports whether two readings in a row have the same hardware. A port that had a
// link in the earlier one counts as up in the later one, so that it is not locked as unused.
func settle(earlier, later *FingerprintPayload) bool {
	if earlier == nil {
		return false
	}
	later.PrimaryNICs = keepLinksUp(earlier.PrimaryNICs, later.PrimaryNICs)
	a, b := *earlier, *later
	a.PrimaryNICs, b.PrimaryNICs = nicsWithoutLinkState(a.PrimaryNICs), nicsWithoutLinkState(b.PrimaryNICs)
	return reflect.DeepEqual(a, b)
}

func (m *Manager) storeFirstBaseline(live FingerprintPayload) error {
	if len(live.Unreadable) > 0 {
		logging.LogWarn(moduleName, "Edge Guard could not read and does not check yet: "+strings.Join(live.Unreadable, ", "))
	}
	logging.LogInfo(moduleName, "Storing the hardware baseline")
	return m.storeBaseline(live)
}

// loadBaseline returns the stored baseline. One that another version of Edgelet wrote in
// another format, or that cannot be read, counts as not found.
func (m *Manager) loadBaseline() (FingerprintPayload, bool, error) {
	token, found, err := store.GetInstance().GetEdgeGuardSignature()
	if err != nil || !found {
		return FingerprintPayload{}, false, err
	}
	schema, data, err := auth.EdgeGuardBaselineFromJWT(token)
	if err != nil {
		logging.LogWarn(moduleName, fmt.Sprintf("The stored Edge Guard baseline is not valid, a new one replaces it: %v", err))
		return FingerprintPayload{}, false, nil
	}
	if schema != fingerprintSchema {
		logging.LogInfo(moduleName, "The stored Edge Guard baseline is from another version of Edgelet, a new one replaces it")
		return FingerprintPayload{}, false, nil
	}
	var baseline FingerprintPayload
	if err := json.Unmarshal(data, &baseline); err != nil {
		logging.LogWarn(moduleName, fmt.Sprintf("The stored Edge Guard baseline is not valid, a new one replaces it: %v", err))
		return FingerprintPayload{}, false, nil
	}
	return baseline, true, nil
}

func (m *Manager) storeBaseline(baseline FingerprintPayload) error {
	data, err := json.Marshal(baseline)
	if err != nil {
		return fmt.Errorf("encode the hardware baseline: %w", err)
	}
	token, err := auth.GetJWTManager().GenerateEdgeGuardJWT(fingerprintSchema, data, baselineTTL)
	if err != nil {
		return fmt.Errorf("sign the hardware baseline: %w", err)
	}
	if err := store.GetInstance().UpsertEdgeGuardSignature(token); err != nil {
		return fmt.Errorf("store the hardware baseline: %w", err)
	}
	return nil
}

func (m *Manager) logDownwardLinks(locked, live []NICIdentity) {
	notices, next := applyDownwardObservations(m.observedLinks, locked, live)
	m.observedLinks = next
	for _, notice := range notices {
		logging.LogWarn(moduleName, notice.message)
	}
}

// handleHardwareChange warns the Controller and then deprovisions the node.
func (m *Manager) handleHardwareChange(ctx context.Context, changes []hardwareChange) {
	uuid, _ := m.config.NodeIdentity()
	for _, change := range changes {
		logging.LogWarn(moduleName, fmt.Sprintf("Hardware change in %s: %s", change.section, change.detail))
	}
	warning := hardwareWarning + ": " + strings.Join(sectionNames(changes), ", ")
	statusreporter.GetInstance().UpdateSupervisorStatus(func(status *models.SupervisorStatus) {
		status.SetDaemonStatus(models.ModuleStatusWarning)
		status.SetWarningMessage(warning)
	})

	sent := m.sendWarning(ctx)
	// A new provisioning can keep the UUID, but it always deletes the baseline.
	_, found, err := m.loadBaseline()
	if current, _ := m.config.NodeIdentity(); ctx.Err() != nil || current != uuid || (err == nil && !found) {
		// Edge Guard was turned off or the node was provisioned again meanwhile.
		clearWarning(warning)
		return
	}
	if !sent {
		logging.LogWarn(moduleName, "The Controller did not get the warning about the hardware change")
	}

	logging.LogWarn(moduleName, "Hardware change confirmed - deprovisioning the node")
	if err := m.agent.Deprovision(false); err != nil {
		logging.LogError(moduleName, "Failed to deprovision agent", err)
		if current, _ := m.config.NodeIdentity(); current != "" {
			// Still provisioned: keep the baseline, so that the next check finds the change again.
			return
		}
	}
	if err := store.GetInstance().DeleteEdgeGuardSignature(); err != nil {
		logging.LogError(moduleName, "Failed to delete the Edge Guard baseline", err)
	}
}

// sendWarning sends the status with the warning. At the start of Edgelet the connection to
// the Controller can come later than the first check, so it tries for some time.
func (m *Manager) sendWarning(ctx context.Context) bool {
	deadline := time.Now().Add(m.warningLimit)
	for {
		if m.agent.PostStatus() {
			return true
		}
		if time.Now().After(deadline) || !sleep(ctx, m.warningDelay) {
			return false
		}
	}
}

func clearWarning(warning string) {
	statusreporter.GetInstance().UpdateSupervisorStatus(func(status *models.SupervisorStatus) {
		if status.WarningMessage != warning {
			return
		}
		status.SetWarningMessage("")
		if status.DaemonStatus == models.ModuleStatusWarning {
			status.SetDaemonStatus(models.ModuleStatusRunning)
		}
	})
}

func sectionNames(changes []hardwareChange) []string {
	names := make([]string, 0, len(changes))
	for _, change := range changes {
		names = append(names, change.section)
	}
	return names
}

// sleep waits and reports whether the context is still live.
func sleep(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// collectFingerprint reads the hardware identity and normalizes it.
func collectFingerprint(ctx context.Context) FingerprintPayload {
	payload := collectPlatformFingerprint(ctx)
	cpuInfo, err := cpu.Info()
	payload.noteUnreadable(sectionCPU, err)
	if err == nil && len(cpuInfo) > 0 {
		cpuData := cpuInfo[0]
		payload.CPU.Vendor = cpuData.VendorID
		payload.CPU.ModelName = cpuData.ModelName
		payload.CPU.Family = cpuData.Family
		payload.CPU.Model = cpuData.Model
		payload.CPU.Stepping = cpuData.Stepping
		if payload.CPU.Processors == "" {
			cores, err := cpu.Counts(false)
			payload.noteUnreadable(sectionCPU, err)
			if cores <= 0 {
				cores = int(cpuData.Cores)
			}
			payload.CPU.PhysicalCores = cores
		}
	}
	return normalizeFingerprintPayload(payload)
}
