package processmanager

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/config"
	"github.com/eclipse-iofog/edgelet/internal/modelcatalog"
	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/network"
	"github.com/eclipse-iofog/edgelet/internal/runtimeops"
	"github.com/eclipse-iofog/edgelet/internal/statusreporter"
	"github.com/eclipse-iofog/edgelet/internal/store"
	"github.com/eclipse-iofog/edgelet/internal/utils"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
	"github.com/eclipse-iofog/edgelet/internal/workloadmeta"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
	"github.com/eclipse-iofog/edgelet/pkg/imageref"
	"github.com/google/uuid"
	"gopkg.in/yaml.v3"
)

const (
	ProcessManagerModuleName  = "Process Manager"
	shutdownDrainBaseTimeout  = 30 * time.Second
	shutdownDrainPerContainer = 10 * time.Second
	shutdownDrainMaxTimeout   = 180 * time.Second
	shutdownDrainMaxWorkers   = 8
	shutdownDrainPollInterval = 1 * time.Second
	localReconcileMaxFailures = 5
	maxTaskRetries            = 5
)

// ProcessManager manages container lifecycle via a ContainerEngine.
type ProcessManager struct {
	engine                       engine.ContainerEngine
	engineMu                     sync.RWMutex
	engineName                   string
	microserviceManager          MicroserviceManagerInterface
	containerManager             *ContainerManager
	taskQueue                    *TaskQueue
	updateChan                   chan struct{}
	ctx                          context.Context
	cancel                       context.CancelFunc
	wg                           sync.WaitGroup
	logger                       *logging.ModuleLogger
	startMicroserviceFn          func(microserviceUUID string) error
	removeContainerByIDFn        func(containerID string) error
	launchLocalDeploymentFn      func(item *models.LocalDeployedMicroservice, now int64)
	launchControlPlaneFn         func(item *models.ControlPlaneDeployment, now int64)
	recreateLocalDeploymentFn    func(item *models.LocalDeployedMicroservice, pullImage bool, now int64) error
	recreateControlPlaneFn       func(item *models.ControlPlaneDeployment, pullImage bool, now int64) error
	getContainerStatusFn         func(containerID, microserviceUUID string) (*models.MicroserviceStatus, error)
	reconcileMonitorTick         uint64
	localLaunchLocks             sync.Map // microservice UUID -> *sync.Mutex
	replacements                 replacementLocks
	removedLocalMicroservices    sync.Map // microservice UUID -> struct{}, removals since the start
	catalogDiskDirectory         string
	controlPlanePullOnRecreate   bool
	controlPlanePullOnRecreateMu sync.Mutex
	// controlPlaneMu is held while a command or a reconcile replaces the
	// controller container, so that only one of them starts it.
	controlPlaneMu sync.Mutex
	// controlPlaneRemovalMu guards the two fields below. A delete uses them to
	// end an image pull of the holder of controlPlaneMu.
	controlPlaneRemovalMu    sync.Mutex
	controlPlaneRemovals     int
	controlPlanePullCancel   context.CancelFunc
	execRegistry             *ExecSessionRegistry
	watchdogLocalModelsMu    sync.Mutex
	watchdogLocalModelsFn    func()
	watchdogLocalKnowledgeMu sync.Mutex
	watchdogLocalKnowledgeFn func()

	// reconcileMu guards the dirty set and per-workload deadline timers.
	reconcileMu            sync.Mutex
	reconcileDirty         map[string]struct{}
	reconcileDeadlines     map[string]*reconcileDeadline
	reconcileDeadlineAfter func(time.Duration, func()) *time.Timer
	reconcileNow           func() time.Time
	// forceFullSweep runs one full reconcile on the next pass.
	forceFullSweep bool
	lastFullSweep  time.Time
	// lastUnsettledPass is when workloads that do not run as configured were due last.
	lastUnsettledPass time.Time
	// runtimeChanged is set by a container event. The next tick then counts the running
	// containers again.
	runtimeChanged bool
	cleanupFailed  bool // a container that is not configured any more could not be removed
	// runtimeEventStreamDegraded is set when the container event stream is down.
	// The periodic tick still reconciles every workload until the stream is healthy.
	runtimeEventStreamDegraded bool
	eventStreamWarned          bool
	runtimeEvents              chan runtimeEventSignal
	reconcileMonitorRunning    bool
}

// LocalDeployProgressCallback reports local deployment runtime stage transitions.
type LocalDeployProgressCallback func(stage string, message string)

func emitLocalDeployProgress(cb LocalDeployProgressCallback, stage, message string) {
	if cb != nil {
		cb(stage, message)
	}
}

var (
	instance *ProcessManager
	once     sync.Once
)

// GetInstance returns the singleton ProcessManager instance
func GetInstance() *ProcessManager {
	once.Do(func() {
		instance = &ProcessManager{
			logger:       logging.NewModuleLogger(ProcessManagerModuleName),
			updateChan:   make(chan struct{}, 1),
			execRegistry: NewExecSessionRegistry(),
		}
	})
	return instance
}

// SetInstanceForTest replaces the ProcessManager singleton for tests and returns a restore func.
func SetInstanceForTest(pm *ProcessManager) func() {
	prev := instance
	instance = pm
	return func() { instance = prev }
}

// Start starts the ProcessManager with a given container engine.
func (pm *ProcessManager) Start(eng engine.ContainerEngine, microserviceManager MicroserviceManagerInterface) error {
	pm.logger.Info("Starting Process Manager")

	pm.engineMu.Lock()
	pm.engine = eng
	pm.engineMu.Unlock()
	pm.microserviceManager = microserviceManager
	if cfg := config.GetInstance(); cfg != nil {
		pm.engineName = cfg.ContainerEngine
	}
	pm.containerManager = NewContainerManager(eng, microserviceManager, pm.engineName)
	pm.containerManager.catalogDiskDirectory = pm.catalogDiskDirectory

	pm.ctx, pm.cancel = context.WithCancel(context.Background())
	pm.taskQueue = NewTaskQueue(100)
	processManagerStartedAt.Store(time.Now().Unix())
	if pm.runtimeEvents == nil {
		pm.runtimeEvents = make(chan runtimeEventSignal, 32)
	}
	pm.requestFullSweep()

	pm.wg.Add(3)
	go pm.containersMonitor()
	go pm.checkTasks()
	go pm.containerStatsLoop()

	pm.logger.Info("Process Manager started")
	return nil
}

// PrepareStop holds reconcile and ends image pulls. Call it before the API
// server stops: a request that waits for a pull would hold the server open.
func (pm *ProcessManager) PrepareStop() {
	SetQuiesced(true)
	if pm.cancel != nil {
		pm.cancel()
	}
}

// Stop stops the ProcessManager
func (pm *ProcessManager) Stop() error {
	pm.logger.Info("Stopping Process Manager")

	if pm.cancel != nil {
		pm.cancel()
	}

	if pm.taskQueue != nil {
		pm.taskQueue.Close()
	}

	pm.wg.Wait()
	pm.logger.Info("Process Manager stopped")
	return nil
}

// DrainRuntimeForShutdown best-effort drains runtime tasks before manager teardown.
// It is used during daemon shutdown so containerd can stop without lingering shims.
func (pm *ProcessManager) DrainRuntimeForShutdown(timeout time.Duration) error {
	if pm.engine == nil {
		return nil
	}
	startedAt := time.Now()
	initialRuntimeIDs, err := pm.runtimeWorkloadContainerIDs()
	if err != nil {
		return fmt.Errorf("list running containers during shutdown drain: %w", err)
	}
	targetSet := make(map[string]struct{}, len(initialRuntimeIDs))
	for _, id := range initialRuntimeIDs {
		targetSet[id] = struct{}{}
	}
	if timeout <= 0 {
		timeout = adaptiveShutdownDrainTimeout(len(initialRuntimeIDs))
	}
	deadline := startedAt.Add(timeout)

	if len(initialRuntimeIDs) == 0 {
		pm.emitShutdownDrain("shutdown runtime drain complete: no running workload containers", runtimeops.LevelInfo, "", map[string]any{
			"result":         runtimeops.ResultOK,
			"targetCount":    0,
			"stoppedCount":   0,
			"remainingCount": 0,
			"elapsedMs":      0,
		})
		return nil
	}

	for {
		runtimeIDs, err := pm.runtimeWorkloadContainerIDs()
		if err != nil {
			return fmt.Errorf("list running containers during shutdown drain: %w", err)
		}

		stoppedCount := countStoppedTargets(targetSet, runtimeIDs)
		elapsedMs := time.Since(startedAt).Milliseconds()
		if len(runtimeIDs) == 0 {
			pm.emitShutdownDrain("shutdown runtime drain complete: no running workload containers", runtimeops.LevelInfo, "", map[string]any{
				"result":         runtimeops.ResultOK,
				"targetCount":    len(targetSet),
				"stoppedCount":   stoppedCount,
				"remainingCount": 0,
				"elapsedMs":      elapsedMs,
			})
			return nil
		}

		if time.Now().After(deadline) {
			remaining := strings.Join(runtimeIDs, ",")
			pm.emitShutdownDrain("shutdown runtime drain timed out", runtimeops.LevelError, runtimeops.ReasonShutdownDrainTimeout, map[string]any{
				"remainingContainerIds": remaining,
				"result":                runtimeops.ResultFailed,
				"targetCount":           len(targetSet),
				"stoppedCount":          stoppedCount,
				"remainingCount":        len(runtimeIDs),
				"elapsedMs":             elapsedMs,
			})
			return fmt.Errorf(
				"timed out draining runtime containers after %s; remaining container IDs: %s",
				timeout,
				remaining,
			)
		}

		pm.stopRuntimeContainersConcurrently(runtimeIDs)
		time.Sleep(shutdownDrainPollInterval)
	}
}

// DrainRuntimeForDataPlaneShutdown tears down labeled workload containers from the
// runtime before the embedded data-plane stops. Deploy specs in SQLite are preserved;
// ephemeral runtime refs are cleared so reconcile recreates sandboxes after the socket
// returns (BR-24-I1, BR-24-I3).
func (pm *ProcessManager) DrainRuntimeForDataPlaneShutdown(timeout time.Duration) error {
	if pm.engine == nil {
		return nil
	}
	initialRuntimeIDs, err := pm.runtimeWorkloadContainerIDsWithRetry(3 * time.Second)
	if err != nil {
		pm.clearWorkloadRuntimeRefsForDataPlaneDrainRecovery()
		// Socket may already be down during edgelet-containerd SIGTERM; clear refs so
		// reconcile recreates workloads after the data plane comes back (BR-24-E5).
		pm.logger.Warnf("data-plane drain: runtime list unavailable (%v); cleared workload refs for recovery", err)
		return nil
	}
	drainErr := pm.teardownRuntimeWorkloadForDataPlaneShutdown(initialRuntimeIDs, timeout)
	pm.clearWorkloadRuntimeRefsForDataPlaneDrainRecovery()
	return drainErr
}

func (pm *ProcessManager) runtimeWorkloadContainerIDsWithRetry(budget time.Duration) ([]string, error) {
	if budget <= 0 {
		budget = 10 * time.Second
	}
	deadline := time.Now().Add(budget)
	var lastErr error
	for {
		ids, err := pm.runtimeWorkloadContainerIDs()
		if err == nil {
			return ids, nil
		}
		lastErr = err
		if !isRetryableRuntimeListError(err) || !time.Now().Before(deadline) {
			break
		}
		time.Sleep(shutdownDrainPollInterval)
	}
	return nil, lastErr
}

func isRetryableRuntimeListError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "connection refused") ||
		strings.Contains(msg, "connection error") ||
		strings.Contains(msg, "unavailable") ||
		strings.Contains(msg, "not ready")
}

func (pm *ProcessManager) clearWorkloadRuntimeRefsForDataPlaneDrainRecovery() {
	if pm == nil {
		return
	}
	if items, err := store.GetInstance().ListLocalWorkloads(); err == nil {
		for _, item := range items {
			if item == nil || item.DesiredState != "running" {
				continue
			}
			pm.clearLocalWorkloadRuntimeRef(item.LocalUUID)
		}
	}
	_ = store.GetInstance().ClearRuntimeContainerRefs("")
	_ = store.GetInstance().ClearControllerMicroserviceRuntimeFields()
}

func (pm *ProcessManager) clearLocalWorkloadRuntimeRef(localUUID string) {
	item, err := store.GetInstance().GetLocalWorkload(localUUID)
	if err != nil || item == nil {
		return
	}
	if item.DesiredState != "running" {
		return
	}
	item.ContainerID = ""
	item.RuntimeState = "pending"
	item.State = item.RuntimeState
	item.FailureCount = 0
	_ = persistLocalWorkloadIfPresent(item)
}

func adaptiveShutdownDrainTimeout(containerCount int) time.Duration {
	if containerCount < 0 {
		containerCount = 0
	}
	timeout := shutdownDrainBaseTimeout + (time.Duration(containerCount) * shutdownDrainPerContainer)
	if timeout > shutdownDrainMaxTimeout {
		return shutdownDrainMaxTimeout
	}
	return timeout
}

func shutdownDrainWorkerCount(containerCount int) int {
	if containerCount <= 0 {
		return 1
	}
	if containerCount < shutdownDrainMaxWorkers {
		return containerCount
	}
	return shutdownDrainMaxWorkers
}

func (pm *ProcessManager) runtimeWorkloadContainerIDs() ([]string, error) {
	running, err := pm.engine.GetRunningContainers()
	if err != nil {
		return nil, err
	}
	idsSet := make(map[string]struct{}, len(running))
	for _, container := range running {
		if msUUID := pm.engine.GetContainerMicroserviceUUID(container); msUUID != "" {
			if strings.TrimSpace(container.ID) == "" {
				continue
			}
			idsSet[container.ID] = struct{}{}
		}
	}
	ids := make([]string, 0, len(idsSet))
	for id := range idsSet {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids, nil
}

func countStoppedTargets(targetSet map[string]struct{}, remaining []string) int {
	if len(targetSet) == 0 {
		return 0
	}
	remainingSet := make(map[string]struct{}, len(remaining))
	for _, id := range remaining {
		remainingSet[id] = struct{}{}
	}
	stopped := 0
	for id := range targetSet {
		if _, ok := remainingSet[id]; !ok {
			stopped++
		}
	}
	return stopped
}

func (pm *ProcessManager) stopRuntimeContainersConcurrently(containerIDs []string) {
	if len(containerIDs) == 0 {
		return
	}
	workerCount := shutdownDrainWorkerCount(len(containerIDs))
	jobs := make(chan string)
	var wg sync.WaitGroup

	worker := func() {
		defer wg.Done()
		for containerID := range jobs {
			pm.stopOneRuntimeContainerForDrain(containerID)
		}
	}

	wg.Add(workerCount)
	for i := 0; i < workerCount; i++ {
		go worker()
	}
	for _, id := range containerIDs {
		jobs <- id
	}
	close(jobs)
	wg.Wait()
}

func (pm *ProcessManager) stopOneRuntimeContainerForDrain(containerID string) {
	msUUID := ""
	if c, err := pm.engine.GetContainerByID(containerID); err == nil && c != nil {
		msUUID = pm.engine.GetContainerMicroserviceUUID(*c)
	}
	stopStart := time.Now()
	if err := pm.engine.StopContainer(containerID); err != nil {
		pm.emitShutdownDrain("shutdown drain: graceful stop failed", runtimeops.LevelWarn, runtimeops.ReasonStopFailed, map[string]any{
			"containerId": containerID,
			"msUUID":      msUUID,
			"error":       err.Error(),
			"durationMs":  time.Since(stopStart).Milliseconds(),
		})
		if killErr := pm.engine.KillContainer(containerID); killErr != nil {
			pm.emitShutdownDrain("shutdown drain: force stop failed", runtimeops.LevelWarn, runtimeops.ReasonStopFailed, map[string]any{
				"containerId": containerID,
				"msUUID":      msUUID,
				"error":       killErr.Error(),
			})
		}
		return
	}
	pm.emitShutdownDrain("shutdown drain: container stopped", runtimeops.LevelInfo, "", map[string]any{
		"containerId": containerID,
		"msUUID":      msUUID,
		"result":      runtimeops.ResultOK,
		"durationMs":  time.Since(stopStart).Milliseconds(),
	})
}

// StopRunningMicroservices stops all running microservices matching the iofogUuid.
// When withCleanup=true (deprovision flow), containers are also removed along with their volumes.
func (pm *ProcessManager) StopRunningMicroservices(iofogUUID string, withCleanup bool) error {
	return pm.StopRunningMicroservicesWithScope(iofogUUID, withCleanup, true)
}

// StopRunningMicroservicesWithScope stops running microservices matching iofogUuid.
// includeLocal=false preserves local-scope workloads during deprovision cleanup.
func (pm *ProcessManager) StopRunningMicroservicesWithScope(iofogUUID string, withCleanup bool, includeLocal bool) error {
	pm.logger.Info("Stop running Microservices")

	// Get all containers regardless of state for complete cleanup
	allContainers, err := pm.engine.GetAllContainers()
	if err != nil {
		pm.logger.Errorf("Error getting all containers: %v", err)
		return err
	}

	cfg := config.GetInstance()
	runningMicroserviceUuids := make([]string, 0)

	for _, container := range allContainers {
		msUUID := workloadmeta.MicroserviceUIDFromLabels(container.Labels)
		if msUUID == "" {
			continue
		}

		if !workloadmeta.IsManagedByIofog(container.Labels) {
			continue
		}
		if !includeLocal && strings.EqualFold(strings.TrimSpace(container.Labels[workloadmeta.LabelScope]), workloadmeta.ScopeLocal) {
			continue
		}
		containerIOFogUUID := strings.TrimSpace(container.Labels[workloadmeta.LabelNodeUID])
		if (containerIOFogUUID != "" && containerIOFogUUID == iofogUUID) || cfg.WatchdogEnabled {
			runningMicroserviceUuids = append(runningMicroserviceUuids, msUUID)
		}
	}

	// Stop (and optionally remove) each matching container.
	// removeImage=false: deprovision path (no image removal).
	for _, msUUID := range runningMicroserviceUuids {
		if withCleanup {
			if err := pm.containerManager.RemoveContainerByMicroserviceUUID(pm.operationContext(msUUID), msUUID, true, false); err != nil {
				pm.logger.Warnf("Error removing microservice %s: %v", msUUID, err)
			}
		} else {
			if err := pm.containerManager.StopContainerByMicroserviceUUID(pm.operationContext(msUUID), msUUID); err != nil {
				pm.logger.Warnf("Error stopping microservice %s: %v", msUUID, err)
			}
		}
	}

	pm.logger.Info("Stopped running Microservices")
	return nil
}

// GetName returns the module name
func (pm *ProcessManager) GetName() string {
	return ProcessManagerModuleName
}

// GetModuleIndex returns the module index
func (pm *ProcessManager) GetModuleIndex() int {
	return utils.ProcessManager
}

// GetLatestMicroservices returns the latest microservices from the microservice manager
func (pm *ProcessManager) GetLatestMicroservices() []*models.Microservice {
	if pm.microserviceManager == nil {
		return []*models.Microservice{}
	}
	return pm.microserviceManager.GetLatestMicroservices()
}

// ConfiguredMicroserviceImages returns image names that scheduled prune must keep:
// controller-managed desired microservices plus local-deployed workloads that are
// not gone. Stopped or restarting local deploys stay in the keep-set so their
// images are not deleted before reconcile recreates the container.
func (pm *ProcessManager) ConfiguredMicroserviceImages() []string {
	seen := make(map[string]struct{})
	names := make([]string, 0)
	add := func(image string) {
		// The engine can list the image under another of its names.
		_, aliases := imageref.Resolve(image, "", true)
		for _, name := range aliases {
			if _, ok := seen[name]; ok {
				continue
			}
			seen[name] = struct{}{}
			names = append(names, name)
		}
	}
	for _, ms := range pm.GetLatestMicroservices() {
		if ms != nil {
			add(ms.ImageName)
			add(ms.ContainerImage())
		}
	}
	items, err := store.GetInstance().ListLocalWorkloads()
	if err != nil {
		return names
	}
	for _, item := range items {
		if item == nil || item.IsGone() {
			continue
		}
		add(item.ImageName)
	}
	return names
}

// SetWatchdogLocalModelsCallback runs when watchdog is on so local Model rows
// and trees are removed (fleet-desired models are kept).
func (pm *ProcessManager) SetWatchdogLocalModelsCallback(fn func()) {
	if pm == nil {
		return
	}
	pm.watchdogLocalModelsMu.Lock()
	defer pm.watchdogLocalModelsMu.Unlock()
	pm.watchdogLocalModelsFn = fn
}

func (pm *ProcessManager) cleanupLocalModelsForWatchdog() {
	if pm == nil || !LocalWorkloadsOutOfScope(config.GetInstance().WatchdogEnabled) {
		return
	}
	pm.watchdogLocalModelsMu.Lock()
	fn := pm.watchdogLocalModelsFn
	pm.watchdogLocalModelsMu.Unlock()
	if fn != nil {
		fn()
	}
}

// SetWatchdogLocalKnowledgeCallback runs when watchdog is on so local Knowledge
// rows and trees are removed (fleet-desired Knowledge is kept).
func (pm *ProcessManager) SetWatchdogLocalKnowledgeCallback(fn func()) {
	if pm == nil {
		return
	}
	pm.watchdogLocalKnowledgeMu.Lock()
	defer pm.watchdogLocalKnowledgeMu.Unlock()
	pm.watchdogLocalKnowledgeFn = fn
}

func (pm *ProcessManager) cleanupLocalKnowledgeForWatchdog() {
	if pm == nil || !LocalWorkloadsOutOfScope(config.GetInstance().WatchdogEnabled) {
		return
	}
	pm.watchdogLocalKnowledgeMu.Lock()
	fn := pm.watchdogLocalKnowledgeFn
	pm.watchdogLocalKnowledgeMu.Unlock()
	if fn != nil {
		fn()
	}
}

// Update notifies the ProcessManager of a full reload.
// Startup and reconnect use this so every workload is reconciled once.
func (pm *ProcessManager) Update() {
	if pm == nil {
		return
	}
	pm.logger.Debug("updates registries list according to the last changes")

	if pm.microserviceManager != nil {
		status := statusreporter.GetInstance().GetProcessManagerStatus()
		if status != nil && status.RegistriesStatus != nil {
			pm.logger.Debug("Updated registries status")
		}
	}

	cpUUID, _, _ := pm.lookupControlPlane()
	locals, localErr := pm.listLocalWorkloadsForReconcile()
	pm.markAllWorkloads(cpUUID, locals, localErr)
	pm.notifyMonitorThread()
}

// notifyMonitorThread wakes up the monitor thread immediately
func (pm *ProcessManager) notifyMonitorThread() {
	if pm == nil || pm.updateChan == nil {
		return
	}
	select {
	case pm.updateChan <- struct{}{}:
	default:
		// Channel full, already notified
	}
}

// containersMonitor monitors containers and handles lifecycle
// uses wait/notify pattern
func (pm *ProcessManager) containersMonitor() {
	defer pm.wg.Done()
	defer func() {
		if r := recover(); r != nil {
			logging.LogError(ProcessManagerModuleName, "Panic recovered", fmt.Errorf("%v", r))
		}
	}()
	pm.setReconcileMonitorRunning(true)
	defer pm.setReconcileMonitorRunning(false)
	cfg := config.GetInstance()
	interval := time.Duration(cfg.MonitorContainersStatusFreqSeconds) * time.Second
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-pm.ctx.Done():
			return
		case <-ticker.C:
			// Continue to monitoring
		case <-pm.updateChan:
			// Continue to monitoring immediately
		case ev := <-pm.runtimeEvents:
			pm.deliverRuntimeEvent(ev)
			continue
		}
		// A deadline that is already waiting shares this pass with the periodic tick.
		pm.drainReconcileWake(ticker)

		ObserveDataPlaneDrainHold()
		if IsQuiesced() {
			pm.logger.Debug("Reconcile quiesced (pending engine restart)")
			continue
		}

		pm.logger.Debug("Start Monitoring containers")
		tickStart := time.Now()
		reconcileStats := &reconcileCycleStats{}

		idle := pm.reconcileScheduled(reconcileStats)
		if pm.takeRuntimeChanged() || !idle {
			pm.cleanupAfterReconcile()
		}
		pm.cleanupLocalModelsForWatchdog()
		pm.cleanupLocalKnowledgeForWatchdog()
		pm.updateCurrentMicroservices()

		desiredCount := 0
		if pm.microserviceManager != nil {
			desiredCount = len(pm.microserviceManager.GetLatestMicroservices())
		}
		runningCount := 0
		if pmStatus := statusreporter.GetInstance().GetProcessManagerStatus(); pmStatus != nil {
			runningCount = pmStatus.RunningMicroservicesCount
		}
		pm.reconcileMonitorTick++
		if shouldEmitReconcileCycle(reconcileStats, pm.reconcileMonitorTick, cfg.LogReconcileCycleEveryNTicks) {
			pm.emitReconcileCycle(tickStart, reconcileStats, desiredCount, runningCount)
		}

		pm.logger.Debug("Finished Monitoring containers")
	}
}

// cleanupAfterReconcile removes what is not configured any more and updates the
// running count. One list of containers serves all steps, because a list asks the
// runtime about every container.
func (pm *ProcessManager) cleanupAfterReconcile() {
	containers, err := pm.deleteRemainingMicroservices()
	if err != nil {
		pm.logger.Errorf("Error getting all containers: %v", err)
		return
	}
	pm.pruneStaleProcessManagerStatuses(containers)
	pm.updateRunningMicroservicesCount(containers)
}

func (pm *ProcessManager) reconcileLocalDeployments() {
	if LocalWorkloadsOutOfScope(config.GetInstance().WatchdogEnabled) {
		return
	}
	items, err := store.GetInstance().ListLocalWorkloads()
	if err != nil {
		pm.logger.Warnf("local reconcile list deployments failed: %v", err)
		return
	}
	for _, item := range items {
		if item == nil || strings.TrimSpace(item.LocalUUID) == "" {
			continue
		}
		pm.reconcileOneLocalDeployment(item)
	}
}

// pruneStaleProcessManagerStatuses drops the statuses of microservices that are
// neither configured nor in runtimeContainers, a list of all containers.
func (pm *ProcessManager) pruneStaleProcessManagerStatuses(runtimeContainers []engine.Container) {
	if pm.microserviceManager == nil || pm.engine == nil {
		pm.logger.Debug("process-manager status prune skipped: dependencies not initialized")
		return
	}

	managedUUIDs := make(map[string]struct{})
	for _, ms := range pm.microserviceManager.GetLatestMicroservices() {
		if ms == nil {
			continue
		}
		uuid := strings.TrimSpace(ms.MicroserviceUUID)
		if uuid != "" {
			managedUUIDs[uuid] = struct{}{}
		}
	}

	localItems, err := store.GetInstance().ListLocalWorkloads()
	if err != nil {
		pm.logger.Warnf("process-manager status prune skipped: local deployment list unavailable err=%v", err)
		return
	}
	localUUIDs := make(map[string]struct{}, len(localItems))
	for _, item := range localItems {
		if item == nil {
			continue
		}
		uuid := strings.TrimSpace(item.LocalUUID)
		if uuid != "" {
			localUUIDs[uuid] = struct{}{}
		}
	}

	runtimeUUIDs := make(map[string]struct{}, len(runtimeContainers))
	for _, container := range runtimeContainers {
		uuid := strings.TrimSpace(workloadmeta.MicroserviceUIDFromLabels(container.Labels))
		if uuid == "" {
			uuid = strings.TrimSpace(pm.engine.GetContainerMicroserviceUUID(container))
		}
		if uuid != "" {
			runtimeUUIDs[uuid] = struct{}{}
		}
	}

	totalSeen := 0
	pruned := 0
	droppedInvalid := 0
	keptManaged := 0
	keptLocal := 0
	keptRuntimeOnly := 0
	statusreporter.GetInstance().PruneProcessManagerStatus(func(uuid string, status *models.MicroserviceStatus) bool {
		totalSeen++
		trimmedUUID := strings.TrimSpace(uuid)
		if trimmedUUID == "" || status == nil {
			droppedInvalid++
			pruned++
			return true
		}
		if _, ok := managedUUIDs[trimmedUUID]; ok {
			keptManaged++
			return false
		}
		if _, ok := localUUIDs[trimmedUUID]; ok {
			keptLocal++
			return false
		}
		if _, ok := runtimeUUIDs[trimmedUUID]; ok {
			keptRuntimeOnly++
			return false
		}
		// Keep terminal tombstones until FieldAgent posts status and calls
		// RemoveNotRunningMicroserviceStatus after a successful controller PUT.
		if isProcessManagerStatusReportTombstone(status) {
			return false
		}
		pruned++
		return true
	})
	pm.logger.Debugf(
		"process-manager status prune total=%d pruned=%d droppedInvalid=%d keptManaged=%d keptLocal=%d keptRuntimeOnly=%d",
		totalSeen,
		pruned,
		droppedInvalid,
		keptManaged,
		keptLocal,
		keptRuntimeOnly,
	)
}

func loadLocalWorkload(uuid string) *models.LocalDeployedMicroservice {
	item, err := store.GetInstance().GetLocalWorkload(strings.TrimSpace(uuid))
	if err != nil || item == nil {
		return nil
	}
	return item
}

func persistLocalWorkloadIfPresent(item *models.LocalDeployedMicroservice) error {
	if item == nil || strings.TrimSpace(item.LocalUUID) == "" {
		return nil
	}
	stored := loadLocalWorkload(item.LocalUUID)
	if stored == nil {
		return nil
	}
	// A reconcile that loaded the previous generation must not write it back
	// over an apply that has already stored a newer one.
	if stored.Generation > item.Generation {
		return nil
	}
	if sameLocalWorkload(stored, item) {
		return nil
	}
	return store.GetInstance().UpsertLocalWorkload(item)
}

// sameLocalWorkload reports whether a and b differ in their check times only. A check
// that finds nothing new is not written, so an idle node does not write to its disk.
func sameLocalWorkload(a, b *models.LocalDeployedMicroservice) bool {
	x, y := *a, *b
	if (x.DeletedAt == nil) != (y.DeletedAt == nil) || (x.DeletedAt != nil && *x.DeletedAt != *y.DeletedAt) {
		return false
	}
	x.DeletedAt, y.DeletedAt = nil, nil
	x.LastTransitionAt, y.LastTransitionAt = 0, 0
	x.LastReconcileAt, y.LastReconcileAt = 0, 0
	return x == y
}

func (pm *ProcessManager) reconcileOneLocalDeployment(item *models.LocalDeployedMicroservice) {
	if item == nil {
		return
	}
	unlock, ok := pm.tryLockReplacement(item.LocalUUID)
	if !ok {
		pm.logger.Debugf("Skipping local reconcile for %s: a command is replacing the container", item.LocalUUID)
		return
	}
	defer unlock()
	current := loadLocalWorkload(item.LocalUUID)
	if current == nil {
		return
	}
	item = current
	nowSec := time.Now().Unix()
	item.NormalizeDefaults()
	item.LastReconcileAt = nowSec

	desired := strings.ToLower(strings.TrimSpace(item.DesiredState))
	if desired == "" {
		desired = "running"
	}

	var container *engine.Container
	var err error
	if pm.containerManager != nil {
		container, err = pm.containerManager.GetContainerForMicroservice(item.LocalUUID)
	}
	if err != nil {
		item.LastError = err.Error()
		item.RuntimeState = "unknown"
		if desired == "deleted" {
			item.RuntimeState = "deleting"
		}
		_ = persistLocalWorkloadIfPresent(item)
		return
	}

	switch desired {
	case "stopped":
		pm.reconcileLocalDesiredStopped(item, container, nowSec)
	case "deleted":
		pm.reconcileLocalDesiredDeleted(item, container, nowSec)
	default:
		pm.reconcileLocalDesiredRunning(item, container, nowSec)
	}
}

func (pm *ProcessManager) reconcileLocalDesiredDeleted(item *models.LocalDeployedMicroservice, container *engine.Container, now int64) {
	if loadLocalWorkload(item.LocalUUID) == nil {
		return
	}
	item.LastTransitionAt = now
	item.ObservedGeneration = item.Generation
	if item.DeletedAt == nil {
		ts := now
		item.DeletedAt = &ts
	}
	if container != nil && strings.TrimSpace(container.ID) != "" {
		if err := pm.removeLocalContainerByID(container.ID); err != nil {
			item.LastError = err.Error()
			item.RuntimeState = "deleting"
			item.State = item.RuntimeState
			_ = persistLocalWorkloadIfPresent(item)
			return
		}
	}
	pm.releaseCatalog(item.LocalUUID)
	_ = store.GetInstance().DeleteLocalWorkload(item.LocalUUID)
}

func (pm *ProcessManager) reconcileLocalDesiredStopped(item *models.LocalDeployedMicroservice, container *engine.Container, now int64) {
	item.ObservedGeneration = item.Generation
	item.LastTransitionAt = now
	if container != nil {
		if err := pm.StopMicroservice(item.LocalUUID); err != nil {
			item.LastError = err.Error()
			item.RuntimeState = "stopping"
			item.State = item.RuntimeState
			_ = persistLocalWorkloadIfPresent(item)
			return
		}
	}
	item.RuntimeState = "stopped"
	item.State = item.RuntimeState
	item.FailureCount = 0
	_ = persistLocalWorkloadIfPresent(item)
}

func (pm *ProcessManager) reconcileLocalDesiredRunning(item *models.LocalDeployedMicroservice, container *engine.Container, now int64) {
	if localDeploymentLaunchInFlight(item, now) {
		pm.logger.Debugf(
			"Skipping local reconcile for %s: apply in-flight (generation=%d observed=%d)",
			item.LocalUUID,
			item.Generation,
			item.ObservedGeneration,
		)
		return
	}
	if container == nil {
		if !GetRestartStuckChecker().PullReady(item.LocalUUID, localDesiredImage(item), recreateSkipNone) {
			pm.delayImagePull(item.LocalUUID, "ADD")
			return
		}
		pm.launchLocalDeploymentWithHook(item, now)
		return
	}

	status, err := pm.getLocalContainerStatus(container.ID, item.LocalUUID)
	if err != nil {
		item.RuntimeState = "unknown"
		item.State = item.RuntimeState
		item.LastError = err.Error()
		item.LastTransitionAt = now
		_ = persistLocalWorkloadIfPresent(item)
		return
	}

	runtime := strings.ToLower(string(status.Status))
	item.RuntimeState = runtime
	item.State = runtime
	item.ContainerID = container.ID
	item.LastTransitionAt = now

	switch runtime {
	case "running":
		if pm.refreshLocalCatalogIfNeeded(item, now) {
			return
		}
		item.ObservedGeneration = item.Generation
		item.FailureCount = 0
	case "created":
		if err := pm.startStoredLocalMicroservice(item); err != nil {
			if errors.Is(err, engine.ErrReconcilePaused) {
				return
			}
			if errors.Is(err, errVolumeInUse) {
				pm.noteLocalVolumeHold(item)
				return
			}
			if nr, ok := engine.IsNonRestartableContainerError(err); ok {
				pm.logger.Warnf(
					"local reconcile created start failed with non-restartable terminal state localUUID=%s containerID=%s reason=%s exitCode=%d criMessage=%q decision=recreate",
					item.LocalUUID,
					container.ID,
					nr.Reason,
					nr.ExitCode,
					nr.Message,
				)
				if recErr := pm.recreateLocalDeployment(item, false, now); recErr != nil {
					_ = recErr
				}
				return
			}
			pm.bumpLocalFailure(item, err, "created")
		} else {
			item.RuntimeState = "running"
			item.State = item.RuntimeState
			item.ObservedGeneration = item.Generation
			item.FailureCount = 0
		}
	case "exiting":
		if force, reason, exitCode := shouldForceRecreateFromStatus(status); force {
			pm.logger.Warnf(
				"local reconcile exiting with non-restartable terminal state localUUID=%s containerID=%s reason=%s exitCode=%d decision=recreate",
				item.LocalUUID,
				container.ID,
				reason,
				exitCode,
			)
			if recErr := pm.recreateLocalDeployment(item, false, now); recErr == nil || runtimeWaitErr(recErr) {
				return
			}
		}
		if err := pm.startStoredLocalMicroservice(item); err != nil {
			if errors.Is(err, engine.ErrReconcilePaused) {
				return
			}
			if errors.Is(err, errVolumeInUse) {
				pm.noteLocalVolumeHold(item)
				return
			}
			if nr, ok := engine.IsNonRestartableContainerError(err); ok {
				pm.logger.Warnf(
					"local reconcile exiting start failed with non-restartable terminal state localUUID=%s containerID=%s reason=%s exitCode=%d criMessage=%q decision=recreate",
					item.LocalUUID,
					container.ID,
					nr.Reason,
					nr.ExitCode,
					nr.Message,
				)
				if recErr := pm.recreateLocalDeployment(item, false, now); recErr == nil || runtimeWaitErr(recErr) {
					return
				}
			}
			pm.bumpLocalFailure(item, err, "exiting")
		} else {
			item.RuntimeState = "running"
			item.State = item.RuntimeState
			item.ObservedGeneration = item.Generation
			item.FailureCount = 0
		}
		_ = persistLocalWorkloadIfPresent(item)
		return
	case "failed", "unknown":
		pm.bumpLocalFailure(item, fmt.Errorf("runtime state=%s", runtime), runtime)
	default:
		if status.ErrorMessage != nil {
			item.LastError = strings.TrimSpace(*status.ErrorMessage)
		}
	}

	_ = persistLocalWorkloadIfPresent(item)
}

func runtimeWaitErr(err error) bool {
	return errors.Is(err, errVolumeInUse) || errors.Is(err, engine.ErrReconcilePaused)
}

func pauseLocalLaunch(item *models.LocalDeployedMicroservice, now int64) {
	if item == nil {
		return
	}
	item.RuntimeState = "queued"
	item.State = item.RuntimeState
	item.LastTransitionAt = now
	_ = persistLocalWorkloadIfPresent(item)
}

func (pm *ProcessManager) bumpLocalFailure(item *models.LocalDeployedMicroservice, cause error, runtime string) {
	item.FailureCount++
	item.RestartCount++
	if cause != nil {
		item.LastError = cause.Error()
	}
	if item.FailureCount >= localReconcileMaxFailures {
		item.RuntimeState = "stuck_in_restart"
		item.State = item.RuntimeState
		return
	}
	item.RuntimeState = runtime
	item.State = item.RuntimeState
}

func (pm *ProcessManager) launchLocalDeployment(item *models.LocalDeployedMicroservice, now int64) {
	doc, err := decodeLocalDeployManifest(item.ManifestYAML)
	if err != nil {
		item.RuntimeState = "failed"
		item.State = item.RuntimeState
		pm.bumpLocalFailure(item, err, item.RuntimeState)
		item.LastTransitionAt = now
		_ = persistLocalWorkloadIfPresent(item)
		return
	}

	image := doc.ManifestImage()
	localMS := models.BuildMicroserviceFromLocalManifest(doc, item.LocalUUID, image)
	if pm.deferVolumeCreate(localMS, nil) {
		item.LastError = volumeInUseStatusText
		item.LastTransitionAt = now
		_ = persistLocalWorkloadIfPresent(item)
		return
	}
	registry := models.NewRegistry(2, "from_cache", true, "", "", "")
	if doc.Spec.Registry != nil {
		if reg, err := store.GetInstance().GetLocalRegistry(*doc.Spec.Registry); err == nil && reg != nil {
			registry = reg
			localMS.RegistryID = reg.ID
		}
	}

	item.RuntimeState = "starting"
	item.State = item.RuntimeState
	item.LastStartAttemptAt = now
	item.LastTransitionAt = now
	_ = persistLocalWorkloadIfPresent(item)

	hostIP := network.GetInstance().GetCurrentIPAddress()
	containerID, err := pm.LaunchLocalMicroservice(localMS, registry, hostIP)
	if err != nil {
		if errors.Is(err, engine.ErrReconcilePaused) {
			pauseLocalLaunch(item, now)
			return
		}
		if errors.Is(err, errVolumeInUse) {
			pm.noteLocalVolumeHold(item)
			return
		}
		if isImagePullMiss(err) {
			pm.noteLocalImagePullMiss(item, image, err, false)
			item.LastTransitionAt = now
			return
		}
		if errors.Is(err, modelcatalog.ErrWaiting) {
			item.RuntimeState = "queued"
			item.State = item.RuntimeState
			item.LastError = models.CatalogWaitingMessage
			item.LastTransitionAt = now
			_ = persistLocalWorkloadIfPresent(item)
			return
		}
		item.RuntimeState = "failed"
		item.State = item.RuntimeState
		pm.bumpLocalFailure(item, err, item.RuntimeState)
		item.LastTransitionAt = now
		_ = persistLocalWorkloadIfPresent(item)
		return
	}
	if localMicroserviceRemoved(item.LocalUUID) {
		pm.FinishLocalMicroserviceRemoval(item, containerID)
		return
	}
	item.ContainerID = containerID
	item.ImageName = image
	item.RuntimeState = "running"
	item.State = item.RuntimeState
	item.ObservedGeneration = item.Generation
	item.FailureCount = 0
	item.LastTransitionAt = now
	clearImagePullFailure(item.LocalUUID)
	_ = persistLocalWorkloadIfPresent(item)
}

// startStoredLocalMicroservice starts the container of item. A container that cannot
// start again is replaced, so item gets the container ID that is stored afterwards.
func (pm *ProcessManager) startStoredLocalMicroservice(item *models.LocalDeployedMicroservice) error {
	_ = persistLocalWorkloadIfPresent(item)
	err := pm.startLocalMicroservice(item.LocalUUID)
	if stored := loadLocalWorkload(item.LocalUUID); stored != nil && stored.ContainerID != "" {
		item.ContainerID = stored.ContainerID
	}
	return err
}

func (pm *ProcessManager) startLocalMicroservice(microserviceUUID string) error {
	if pm.startMicroserviceFn != nil {
		return pm.startMicroserviceFn(microserviceUUID)
	}
	return pm.startMicroservice(microserviceUUID)
}

func (pm *ProcessManager) removeLocalContainerByID(containerID string) error {
	if pm.removeContainerByIDFn != nil {
		return pm.removeContainerByIDFn(containerID)
	}
	return pm.RemoveContainerByContainerID(containerID)
}

func (pm *ProcessManager) launchLocalDeploymentWithHook(item *models.LocalDeployedMicroservice, now int64) {
	if pm.launchLocalDeploymentFn != nil {
		pm.launchLocalDeploymentFn(item, now)
		return
	}
	pm.launchLocalDeployment(item, now)
}

func (pm *ProcessManager) getLocalContainerStatus(containerID, microserviceUUID string) (*models.MicroserviceStatus, error) {
	if pm.getContainerStatusFn != nil {
		return pm.getContainerStatusFn(containerID, microserviceUUID)
	}
	if pm.engine == nil {
		return nil, errors.New("process manager engine is not initialized")
	}
	return pm.engine.GetContainerStatus(containerID, microserviceUUID)
}

// checkTasks is a long-running goroutine that drains the task queue.
// It blocks on each Get() call and exits cleanly when the context is canceled.
//
// Tasks that only start a container run at the same time, so that a node with many
// microservices starts quickly after a reboot. Every other task runs alone, in the order
// of the queue: a removed microservice can hold a port or a volume that the next one
// needs. A microservice with a later schedule waits for the ones before it.
func (pm *ProcessManager) checkTasks() {
	defer pm.wg.Done()
	pm.dispatchTasks(pm.runTaskRecovered)
}

func (pm *ProcessManager) dispatchTasks(run func(*ContainerTask)) {
	var running sync.WaitGroup
	defer running.Wait()
	slots := make(chan struct{}, reconcileWorkers)
	schedule := 0
	for {
		task, ok := pm.taskQueue.Get(pm.ctx)
		if !ok {
			// Context canceled — stop processing.
			return
		}
		if !task.onlyStarts() {
			running.Wait()
			run(task)
			continue
		}
		if ms := pm.microserviceManager.FindLatestMicroserviceByUUID(task.MicroserviceUUID); ms != nil && ms.Schedule != schedule {
			running.Wait()
			schedule = ms.Schedule
		}
		slots <- struct{}{}
		running.Go(func() {
			defer func() { <-slots }()
			run(task)
		})
	}
}

func (pm *ProcessManager) runTaskRecovered(task *ContainerTask) {
	defer func() {
		if r := recover(); r != nil {
			logging.LogError(ProcessManagerModuleName, "Panic recovered", fmt.Errorf("%v", r))
		}
	}()
	pm.runTask(task)
}

func (pm *ProcessManager) runTask(task *ContainerTask) {
	unlock, ok := pm.tryLockTask(task)
	if !ok {
		pm.logger.Debugf("Task %s for microservice %s waits: a command is replacing the container", task.Action, task.MicroserviceUUID)
		return
	}
	defer unlock()
	if err := pm.executeTask(task); err != nil {
		pm.finishTask(task, err)
	} else if task.createsContainer() {
		// An older attempt that still waits would recreate the new container.
		GetRestartStuckChecker().DropParkedTask(task.MicroserviceUUID)
	}
	// A change that arrived while the task was running is applied now.
	if pm.taskQueue.Done(task) {
		pm.markReconcile(task.MicroserviceUUID)
	}
}

func (pm *ProcessManager) finishTask(task *ContainerTask, err error) {
	if task == nil || err == nil {
		return
	}
	if errors.Is(err, engine.ErrReconcilePaused) {
		if pm.microserviceManager != nil {
			if ms := pm.microserviceManager.FindLatestMicroserviceByUUID(task.MicroserviceUUID); ms != nil {
				ms.SetIsUpdating(false)
			}
		}
		return
	}
	if errors.Is(err, errVolumeInUse) {
		pm.noteVolumeInUse(task.MicroserviceUUID)
		if pm.microserviceManager != nil {
			if ms := pm.microserviceManager.FindLatestMicroserviceByUUID(task.MicroserviceUUID); ms != nil {
				ms.SetIsUpdating(false)
			}
		}
		return
	}
	if isImagePullMiss(err) {
		pm.logger.Warnf("image pull failed for %s: %v", task.MicroserviceUUID, err)
		pm.noteImagePullMiss(task.MicroserviceUUID, task.image, err)
		return
	}
	pm.logger.Errorf("Error executing task %s for microservice %s: %v", task.Action, task.MicroserviceUUID, err)
	if task.Retries < maxTaskRetries {
		pm.retryTask(task)
		return
	}
	pm.emitTaskFailed(task, err)
	pm.logger.Errorf("Task %s for microservice %s failed after %d retries, giving up", task.Action, task.MicroserviceUUID, task.Retries)
	statusreporter.GetInstance().UpdateProcessManagerStatus(func(s *models.ProcessManagerStatus) {
		s.SetMicroservicesState(task.MicroserviceUUID, models.MicroserviceStateFailed)
		errMsg := fmt.Sprintf("Container %s %s operation failed after 5 attempts: %v", task.MicroserviceUUID, task.Action, err)
		s.SetMicroservicesStatusErrorMessage(task.MicroserviceUUID, errMsg)
	})
	if ms := pm.microserviceManager.FindLatestMicroserviceByUUID(task.MicroserviceUUID); ms != nil {
		ms.SetIsUpdating(false)
	}
}

func (pm *ProcessManager) retryTask(task *ContainerTask) {
	task.IncrementRetries()
	pm.emitTaskRetry(task)
	checker := GetRestartStuckChecker()
	delay := checker.ArmFailure(task.MicroserviceUUID)
	checker.ParkTask(task)
	pm.armReconcileDeadline(task.MicroserviceUUID, delay)
}

// enqueueDueRetries queues the retries whose wait has elapsed and returns the
// microservices that they update. A retry for a deleted microservice is dropped.
func (pm *ProcessManager) enqueueDueRetries() []string {
	var queued []string
	for _, task := range GetRestartStuckChecker().TakeDueTasks() {
		if task == nil {
			continue
		}
		if task.createsContainer() && pm.microserviceManager != nil {
			if ms := pm.microserviceManager.FindLatestMicroserviceByUUID(task.MicroserviceUUID); ms != nil && ms.Delete {
				continue
			}
		}
		if pm.addTask(task) && task.createsContainer() {
			queued = append(queued, task.MicroserviceUUID)
		}
	}
	return queued
}

func (pm *ProcessManager) emitTaskRetry(task *ContainerTask) {
	opID := task.OperationID
	if opID == "" {
		opID = uuid.NewString()
		task.OperationID = opID
	}
	runtimeops.Emit(pm.ctx, runtimeops.RuntimeEvent{
		Event:       runtimeops.EventTaskRetry,
		Level:       runtimeops.LevelWarn,
		Module:      ProcessManagerModuleName,
		OperationID: opID,
		Engine:      pm.engineName,
		MsUUID:      task.MicroserviceUUID,
		Source:      runtimeops.SourceTask,
		Message:     "task scheduled for retry",
		Fields: map[string]any{
			"action":     string(task.Action),
			"attempt":    task.Retries,
			"maxRetries": maxTaskRetries,
		},
	})
}

func (pm *ProcessManager) emitTaskFailed(task *ContainerTask, err error) {
	opID := task.OperationID
	if opID == "" {
		opID = uuid.NewString()
	}
	errMsg := ""
	if err != nil {
		errMsg = err.Error()
	}
	runtimeops.Emit(pm.ctx, runtimeops.RuntimeEvent{
		Event:       runtimeops.EventTaskFailed,
		Level:       runtimeops.LevelError,
		Module:      ProcessManagerModuleName,
		OperationID: opID,
		Engine:      pm.engineName,
		MsUUID:      task.MicroserviceUUID,
		ReasonCode:  runtimeops.ReasonTaskExhaustedRetries,
		Source:      runtimeops.SourceTask,
		Message:     "task failed after max retries",
		Error:       errMsg,
		Fields: map[string]any{
			"action":  string(task.Action),
			"retries": task.Retries,
		},
	})
}

// operationContext returns a context with a new operationId for non-task call paths.
func (pm *ProcessManager) operationContext(msUUID string) context.Context {
	base := pm.ctx
	if base == nil {
		base = context.Background()
	}
	return runtimeops.WithOperation(base, uuid.NewString(), pm.engineName, msUUID)
}

// executeTask executes a container task
func (pm *ProcessManager) executeTask(task *ContainerTask) error {
	if task.OperationID == "" {
		task.OperationID = uuid.NewString()
	}
	opCtx := runtimeops.WithOperation(pm.ctx, task.OperationID, pm.engineName, task.MicroserviceUUID)
	start := time.Now()

	runtimeops.Emit(opCtx, runtimeops.RuntimeEvent{
		Event:   runtimeops.EventTaskStarted,
		Level:   runtimeops.LevelInfo,
		Module:  ProcessManagerModuleName,
		Source:  runtimeops.SourceTask,
		Message: "task started",
		Fields:  map[string]any{"action": string(task.Action)},
	})

	pm.logger.Debugf("Executing task %s for microservice %s", task.Action, task.MicroserviceUUID)

	ms := pm.microserviceManager.FindLatestMicroserviceByUUID(task.MicroserviceUUID)
	if ms != nil {
		task.image = ms.ImageName
	}

	var err error
	switch task.Action {
	case TaskActionAdd:
		if ms != nil {
			err = pm.containerManager.AddContainer(opCtx, ms)
			err = normalizeCatalogTaskError(task.MicroserviceUUID, err)
		}
	case TaskActionUpdate:
		if ms != nil {
			if pm.alreadyReplaced(task, ms) {
				ms.SetIsUpdating(false)
				break
			}
			update := pm.containerManager.UpdateContainer
			if pm.restartsSameContainer(task, ms) {
				update = pm.containerManager.RestartContainerFromLocalImage
				GetRestartStuckChecker().PullNextRestart(ms.MicroserviceUUID)
			}
			err = update(opCtx, ms, false)
			err = normalizeCatalogTaskError(task.MicroserviceUUID, err)
		}
	case TaskActionRemove:
		err = pm.containerManager.RemoveContainerByMicroserviceUUID(opCtx, task.MicroserviceUUID, false, false)
	case TaskActionRemoveWithCleanup:
		// removeImage=true: clean removal
		err = pm.containerManager.RemoveContainerByMicroserviceUUID(opCtx, task.MicroserviceUUID, true, true)
	case TaskActionStop:
		err = pm.containerManager.StopContainerByMicroserviceUUID(opCtx, task.MicroserviceUUID)
	case TaskActionCreateExec:
		if ms != nil {
			// Exec session creation would create an interactive exec session
			// This requires WebSocket support and is typically handled by the EdgeletAPI
			// For now, log that exec was requested
			pm.logger.Infof("Exec session requested for microservice %s (handled by EdgeletAPI)", ms.MicroserviceUUID)
		}
	default:
		pm.logger.Warnf("Unknown task action: %s", task.Action)
	}

	if err == nil {
		runtimeops.Emit(opCtx, runtimeops.RuntimeEvent{
			Event:      runtimeops.EventTaskCompleted,
			Level:      runtimeops.LevelInfo,
			Module:     ProcessManagerModuleName,
			Source:     runtimeops.SourceTask,
			Result:     runtimeops.ResultOK,
			DurationMs: time.Since(start).Milliseconds(),
			Message:    "task completed",
			Fields:     map[string]any{"action": string(task.Action)},
		})
	}
	return err
}

// addTask adds a task to the queue and emits a structured enqueue audit event.
// It reports whether the task was added.
func (pm *ProcessManager) addTask(task *ContainerTask) bool {
	if task.OperationID == "" {
		task.OperationID = uuid.NewString()
	}
	if !pm.taskQueue.Add(task) {
		pm.logger.Debugf("Task %s for microservice %s not queued", task.Action, task.MicroserviceUUID)
		return false
	}
	queueDepth := pm.taskQueue.Size()
	runtimeops.Emit(pm.ctx, runtimeops.RuntimeEvent{
		Event:       runtimeops.EventTaskEnqueued,
		Level:       runtimeops.LevelInfo,
		Module:      ProcessManagerModuleName,
		OperationID: task.OperationID,
		Engine:      pm.engineName,
		MsUUID:      task.MicroserviceUUID,
		Source:      runtimeops.SourceTask,
		Message:     "task enqueued",
		Fields: map[string]any{
			"action":     string(task.Action),
			"queueDepth": queueDepth,
		},
	})
	return true
}

// handleLatestMicroservices is the core reconciliation loop.
//
// It compares desired state (latestMicroservices from controller) against actual
// Docker state and converges them:
//   - container missing, should exist  → schedule ADD
//   - container exists, marked delete  → schedule REMOVE
//   - container exists, should exist   → schedule UPDATE if configuration drifted
//
// An ADD or UPDATE task sets ms.IsUpdating = true; the loop skips any microservice
// that already has an in-flight task, providing exactly-once per-cycle semantics and
// preventing task-queue flooding.
func (pm *ProcessManager) handleLatestMicroservices(stats *reconcileCycleStats) {
	pm.reconcileControllerMicroservices(nil, stats)
}

// reconcileControllerMicroservices runs the controller reconcile for every
// latest microservice, or only the UUIDs in only when that set is non-nil.
func (pm *ProcessManager) reconcileControllerMicroservices(only map[string]struct{}, stats *reconcileCycleStats) {
	pm.logger.Debug("Start handle latest microservices")

	latestMicroservices := pm.microserviceManager.GetLatestMicroservices()
	// Sort by schedule ascending
	slices.SortFunc(latestMicroservices, func(a, b *models.Microservice) int {
		return cmp.Compare(a.Schedule, b.Schedule)
	})

	for _, ms := range latestMicroservices {
		if only != nil {
			if _, ok := only[strings.TrimSpace(ms.MicroserviceUUID)]; !ok {
				continue
			}
		}
		// Skip microservices that already have an in-flight ADD or UPDATE task.
		// IsUpdating is set before enqueueing and cleared when the task finishes,
		// ensuring we never flood the queue with duplicate tasks.
		if ms.GetIsUpdating() {
			continue
		}
		// A new list from the Controller has new objects without the flag. The task in
		// flight is found by UUID, and the microservice is reconciled again after it.
		// A delete does not wait for the task.
		inFlight := pm.taskQueue.SkipInFlight(ms.MicroserviceUUID)
		if inFlight && !ms.Delete {
			if ms.Rebuild {
				// A restart that is queued must then ask the registry for the image.
				GetRestartStuckChecker().PullNextRestart(ms.MicroserviceUUID)
			}
			continue
		}
		// The task can have ended after this pass read the list.
		ms.DropFinishedRebuild()
		// A command is replacing the container. What this pass would see is not the result.
		if !inFlight && pm.replacements.skipHeld(strings.TrimSpace(ms.MicroserviceUUID)) {
			continue
		}
		if holdReconcile() {
			pm.addReconcileDirty(ms.MicroserviceUUID)
			continue
		}
		if pm.isControlPlaneManagedMicroservice(ms) {
			continue
		}

		container, err := pm.containerManager.GetContainerForMicroservice(ms.MicroserviceUUID)
		if err != nil {
			pm.logger.Warnf("Error getting container for microservice %s: %v", ms.MicroserviceUUID, err)
			continue
		}

		if ms.Delete {
			// Desired state: deleted.
			if container != nil {
				statusreporter.GetInstance().UpdateProcessManagerStatus(func(s *models.ProcessManagerStatus) {
					s.SetMicroservicesState(ms.MicroserviceUUID, models.MicroserviceStateMarkedForDeletion)
				})
				if stats != nil {
					stats.scheduledRemove++
				}
				pm.emitReconcileDecision(ms.MicroserviceUUID, "REMOVE", "delete_requested", "scheduling container removal", runtimeops.LevelInfo, nil)
				pm.deleteMicroservice(ms)
			} else {
				pm.releaseCatalog(ms.MicroserviceUUID)
			}
			// If container is already gone, nothing to do.
			continue
		}

		// Desired state: running.
		if container == nil {
			if !pm.applyCatalogStartGate(ms) {
				continue
			}
			skip := pm.recreateSkipReason(ms)
			if ms.IsStuckInRestart && !ms.Rebuild {
				existing := statusreporter.GetInstance().GetProcessManagerStatus().GetMicroserviceStatus(ms.MicroserviceUUID)
				if forceRecreate, reason, exitCode := shouldForceRecreateFromStatus(existing); forceRecreate {
					pm.emitReconcileDecision(ms.MicroserviceUUID, "ADD", "stuck_gate_bypass", "bypassing stuck gate for terminal runtime state", runtimeops.LevelWarn, map[string]any{
						"containerId": existing.ContainerID,
						"exitCode":    exitCode,
						"detail":      reason,
					})
					ms.IsStuckInRestart = false
					if skip == recreateSkipNone {
						skip = recreateSkipNonRestartable
					}
				} else {
					pm.logger.Debugf("Skipping stuck microservice %s (rebuild not requested)", ms.MicroserviceUUID)
					continue
				}
			}
			// If status is FAILED and Rebuild not requested, skip — do not re-add
			if pmStatus := statusreporter.GetInstance().GetProcessManagerStatus(); pmStatus != nil {
				if st := pmStatus.LookupMicroserviceStatus(ms.MicroserviceUUID); st != nil &&
					st.Status == models.MicroserviceStateFailed && !ms.Rebuild && !hasCatalogItems(ms) {
					pm.logger.Debugf("Skipping failed microservice %s (rebuild not requested)", ms.MicroserviceUUID)
					continue
				}
			}
			if pm.deferVolumeCreate(ms, nil) {
				continue
			}
			existing := lookupReporterStatus(ms.MicroserviceUUID)
			released := volumeWaitActive(existing)
			if released {
				pm.clearVolumeWait(ms.MicroserviceUUID)
			}
			if crashDrivenMissing(existing) && !ms.Rebuild && !released {
				pm.recordRestart(ms.MicroserviceUUID)
			}
			if !GetRestartStuckChecker().PullReady(ms.MicroserviceUUID, ms.ImageName, skip) {
				pm.delayImagePull(ms.MicroserviceUUID, "ADD")
				statusreporter.GetInstance().UpdateProcessManagerStatus(func(s *models.ProcessManagerStatus) {
					s.SetMicroservicesState(ms.MicroserviceUUID, models.MicroserviceStateQueued)
				})
				continue
			}
			if !GetRestartStuckChecker().Ready(ms.MicroserviceUUID, skip) {
				pm.emitRestartBackoff(ms.MicroserviceUUID, "ADD")
				statusreporter.GetInstance().UpdateProcessManagerStatus(func(s *models.ProcessManagerStatus) {
					s.SetMicroservicesState(ms.MicroserviceUUID, models.MicroserviceStateQueued)
				})
				continue
			}
			pm.consumeRebuildSkip(ms, skip)
			// Container is missing — schedule creation. Clear stuck flag when Rebuild=true.
			if stats != nil {
				stats.scheduledAdd++
			}
			pm.emitReconcileDecision(ms.MicroserviceUUID, "ADD", "missing_container", "scheduling container creation", runtimeops.LevelInfo, map[string]any{
				"imageName": ms.ImageName,
			})
			ms.IsStuckInRestart = false
			statusreporter.GetInstance().UpdateProcessManagerStatus(func(s *models.ProcessManagerStatus) {
				s.SetMicroservicesState(ms.MicroserviceUUID, models.MicroserviceStateUnknown)
			})
			pm.addMicroservice(ms)
			continue
		}

		// Container exists and should keep running.
		// Skip containers stuck in restart loop (unless a rebuild was explicitly requested).
		if ms.IsStuckInRestart && !ms.Rebuild {
			continue
		}

		pm.refreshCatalogProjection(ms)

		status, err := pm.engine.GetContainerStatus(container.ID, ms.MicroserviceUUID)
		if err != nil {
			pm.logger.Warnf("Error getting microservice status for %s: %v", ms.MicroserviceUUID, err)
			continue
		}
		checker := GetRestartStuckChecker()
		if status.Status == models.MicroserviceStateRunning {
			checker.ObserveRunning(ms.MicroserviceUUID)
		}
		skip := pm.recreateSkipReason(ms)
		if forceRecreate, reason, exitCode := shouldForceRecreateFromStatus(status); forceRecreate {
			if !ms.Rebuild {
				pm.recordRestart(ms.MicroserviceUUID)
			}
			if skip == recreateSkipNone {
				skip = recreateSkipNonRestartable
			}
			if !checker.Ready(ms.MicroserviceUUID, skip) {
				pm.emitRestartBackoff(ms.MicroserviceUUID, "UPDATE")
				pm.syncRuntimeStatus(ms.MicroserviceUUID, status)
				continue
			}
			if pm.deferVolumeCreate(ms, status) {
				continue
			}
			sandboxID, _ := pm.engine.GetContainerSandboxID(container.ID)
			if stats != nil {
				stats.scheduledUpdate++
			}
			pm.emitReconcileDecision(ms.MicroserviceUUID, "UPDATE", "non_restartable", "recreating after non-restartable terminal state", runtimeops.LevelWarn, map[string]any{
				"containerId": container.ID,
				"sandboxId":   sandboxID,
				"exitCode":    exitCode,
				"detail":      reason,
				"criMessage":  safeErrorMessage(status),
			})
			ms.IsStuckInRestart = false
			ms.SetIsUpdating(true)
			statusreporter.GetInstance().UpdateProcessManagerStatus(func(s *models.ProcessManagerStatus) {
				s.SetMicroservicesState(ms.MicroserviceUUID, models.MicroserviceStateUpdating)
			})
			pm.addTask(newUpdateTask(ms, container, status))
			continue
		}
		if status.Status == models.MicroserviceStateCreated {
			if !checker.Ready(ms.MicroserviceUUID, skip) {
				pm.emitRestartBackoff(ms.MicroserviceUUID, "START")
				pm.syncRuntimeStatus(ms.MicroserviceUUID, status)
				continue
			}
			if pm.deferVolumeCreate(ms, status) {
				continue
			}
			sandboxID, _ := pm.engine.GetContainerSandboxID(container.ID)
			pm.emitReconcileDecision(ms.MicroserviceUUID, "START", "created_container", "starting created container", runtimeops.LevelInfo, map[string]any{
				"containerId": container.ID,
				"sandboxId":   sandboxID,
				"criMessage":  safeErrorMessage(status),
			})
			ran, startErr := pm.startCreatedContainer(ms, container)
			if !ran {
				continue
			}
			if startErr != nil {
				if nr, ok := engine.IsNonRestartableContainerError(startErr); ok {
					pm.recordFailedStart(ms.MicroserviceUUID)
					if skip == recreateSkipNone {
						skip = recreateSkipNonRestartable
					}
					if !checker.Ready(ms.MicroserviceUUID, skip) {
						pm.emitRestartBackoff(ms.MicroserviceUUID, "UPDATE")
						pm.syncRuntimeStatus(ms.MicroserviceUUID, status)
						continue
					}
					if pm.deferVolumeCreate(ms, status) {
						continue
					}
					if stats != nil {
						stats.scheduledUpdate++
					}
					pm.emitReconcileDecision(ms.MicroserviceUUID, "UPDATE", "non_restartable", "recreating after non-restartable start failure", runtimeops.LevelWarn, map[string]any{
						"containerId": container.ID,
						"sandboxId":   sandboxID,
						"exitCode":    nr.ExitCode,
						"detail":      nr.Reason,
						"criMessage":  nr.Message,
					})
					ms.IsStuckInRestart = false
					ms.SetIsUpdating(true)
					statusreporter.GetInstance().UpdateProcessManagerStatus(func(s *models.ProcessManagerStatus) {
						s.SetMicroservicesState(ms.MicroserviceUUID, models.MicroserviceStateUpdating)
					})
					pm.addTask(newUpdateTask(ms, container, status))
					continue
				}
				pm.recordFailedStart(ms.MicroserviceUUID)
				if checker.IsStuckInContainerCreation(ms.MicroserviceUUID) {
					pm.emitReconcileDecision(ms.MicroserviceUUID, "START", "stuck_in_restart", "created start failed repeatedly", runtimeops.LevelWarn, map[string]any{
						"containerId": container.ID,
						"sandboxId":   sandboxID,
						"error":       startErr.Error(),
					})
					status.Status = models.MicroserviceStateStuckInRestart
					ms.IsStuckInRestart = true
					stuckMsg := stuckInRestartErrorMessage(ms.MicroserviceUUID, fmt.Sprintf("Container repeatedly failing to start: %v", startErr))
					status.ErrorMessage = &stuckMsg
					statusreporter.GetInstance().UpdateProcessManagerStatus(func(pmStatus *models.ProcessManagerStatus) {
						syncMicroserviceStatusToReporter(pmStatus, ms.MicroserviceUUID, status)
					})
					continue
				}
				pm.emitReconcileDecision(ms.MicroserviceUUID, "START", "retry_start", "created start failed", runtimeops.LevelWarn, map[string]any{
					"containerId": container.ID,
					"sandboxId":   sandboxID,
					"error":       startErr.Error(),
				})
				statusreporter.GetInstance().UpdateProcessManagerStatus(func(s *models.ProcessManagerStatus) {
					s.SetMicroservicesStatusErrorMessage(ms.MicroserviceUUID, startErr.Error())
					s.SetMicroservicesState(ms.MicroserviceUUID, models.MicroserviceStateCreated)
				})
			} else {
				pm.emitReconcileDecision(ms.MicroserviceUUID, "START", "created_container", "created container started", runtimeops.LevelInfo, map[string]any{
					"containerId": container.ID,
					"sandboxId":   sandboxID,
				})
			}
			continue
		}

		// Detect containers stuck in exit/creation loops and mark them accordingly.
		// Prefer existing error message from engine (e.g. Docker) when available; use static fallback otherwise
		switch status.Status {
		case models.MicroserviceStateExiting:
			if !ms.Rebuild {
				pm.recordRestart(ms.MicroserviceUUID)
			}
			if checker.IsStuck(ms.MicroserviceUUID) {
				status.Status = models.MicroserviceStateStuckInRestart
				ms.IsStuckInRestart = true
				stuckMsg := stuckInRestartErrorMessage(ms.MicroserviceUUID, "Container repeatedly exiting")
				status.ErrorMessage = &stuckMsg
			}
		case models.MicroserviceStateCreated:
			if checker.IsStuckInContainerCreation(ms.MicroserviceUUID) {
				status.Status = models.MicroserviceStateStuckInRestart
				ms.IsStuckInRestart = true
				stuckMsg := stuckInRestartErrorMessage(ms.MicroserviceUUID, "Container repeatedly failing to start")
				status.ErrorMessage = &stuckMsg
			}
		}

		pm.syncRuntimeStatus(ms.MicroserviceUUID, status)

		pm.updateMicroservice(container, ms, status, stats)
	}

	pm.logger.Debug("Finished handle latest microservices")
}

// addMicroservice queues a microservice for creation.
// It marks the microservice as "in-flight" (IsUpdating=true) before enqueuing so that
// subsequent reconciliation cycles skip it until the ADD task finishes.
func (pm *ProcessManager) addMicroservice(ms *models.Microservice) {
	ms.SetIsUpdating(true)
	statusreporter.GetInstance().UpdateProcessManagerStatus(func(status *models.ProcessManagerStatus) {
		if ms.Rebuild {
			status.ResetMicroservicesRestartCount(ms.MicroserviceUUID)
		}
		status.ClearImagePullStatus(ms.MicroserviceUUID)
		status.SetMicroservicesState(ms.MicroserviceUUID, models.MicroserviceStateQueued)
	})
	pm.addTask(NewContainerTask(TaskActionAdd, ms.MicroserviceUUID))
}

// deleteMicroservice queues a microservice for deletion
func (pm *ProcessManager) deleteMicroservice(ms *models.Microservice) {
	// Set status to MARKED_FOR_DELETION (already set in handleLatestMicroservices, but set again for safety)
	statusreporter.GetInstance().UpdateProcessManagerStatus(func(status *models.ProcessManagerStatus) {
		status.SetMicroservicesState(ms.MicroserviceUUID, models.MicroserviceStateMarkedForDeletion)
	})
	if ms.DeleteWithCleanup {
		pm.addTask(NewContainerTask(TaskActionRemoveWithCleanup, ms.MicroserviceUUID))
	} else {
		pm.addTask(NewContainerTask(TaskActionRemove, ms.MicroserviceUUID))
	}
}

// updateMicroservice checks if a container needs updating
func (pm *ProcessManager) updateMicroservice(container *engine.Container, ms *models.Microservice, status *models.MicroserviceStatus, stats *reconcileCycleStats) {
	pm.logger.Debug("Start update microservice")

	if status == nil {
		return
	}

	ms.ContainerID = container.ID

	ip := "0.0.0.0"
	if status.IPAddress != nil && strings.TrimSpace(*status.IPAddress) != "" {
		ip = strings.TrimSpace(*status.IPAddress)
	}
	ms.ContainerIPAddress = &ip

	shouldUpdate := pm.shouldContainerBeUpdated(ms, container, status)
	if !shouldUpdate {
		if status.Status == models.MicroserviceStateRunning {
			clearImagePullFailure(ms.MicroserviceUUID)
		}
		pm.logger.Debug("Finished update microservice")
		return
	}
	if shouldUpdate {
		// A running container is stopped before replacement. The create that
		// follows still refuses to start while a host process holds the volume.
		if status.Status != models.MicroserviceStateRunning && pm.deferVolumeCreate(ms, nil) {
			return
		}
		existing := lookupReporterStatus(ms.MicroserviceUUID)
		released := volumeWaitActive(existing)
		if released {
			pm.clearVolumeWait(ms.MicroserviceUUID)
		}
		if ms.IsStuckInRestart {
			ms.IsStuckInRestart = false
		}
		skip := pm.recreateSkipReason(ms)
		if !GetRestartStuckChecker().PullReady(ms.MicroserviceUUID, ms.ImageName, skip) {
			pm.delayImagePull(ms.MicroserviceUUID, "UPDATE")
			return
		}
		if status.Status != models.MicroserviceStateRunning && !released {
			if !ms.Rebuild {
				pm.recordRestart(ms.MicroserviceUUID)
			}
			if !ms.Rebuild || skip != recreateSkipRebuild {
				if !GetRestartStuckChecker().Ready(ms.MicroserviceUUID, skip) {
					pm.emitRestartBackoff(ms.MicroserviceUUID, "UPDATE")
					return
				}
			}
		}
		pm.consumeRebuildSkip(ms, skip)
		reason := reconcileUpdateReason(ms, status)
		if stats != nil {
			stats.scheduledUpdate++
		}
		pm.emitReconcileDecision(ms.MicroserviceUUID, "UPDATE", reason, "scheduling container update", runtimeops.LevelInfo, map[string]any{
			"containerId": container.ID,
		})
		statusreporter.GetInstance().UpdateProcessManagerStatus(func(status *models.ProcessManagerStatus) {
			if ms.Rebuild {
				status.ResetMicroservicesRestartCount(ms.MicroserviceUUID)
			}
			status.ClearImagePullStatus(ms.MicroserviceUUID)
			status.SetMicroservicesState(ms.MicroserviceUUID, models.MicroserviceStateUpdating)
		})
		pm.addTask(newUpdateTask(ms, container, status))
	}

	pm.logger.Debug("Finished update microservice")
}

// newUpdateTask returns the task that replaces the container of ms. It is a restart when the
// container has stopped and the Controller asked for nothing.
func newUpdateTask(ms *models.Microservice, container *engine.Container, status *models.MicroserviceStatus) *ContainerTask {
	task := NewContainerTask(TaskActionUpdate, ms.MicroserviceUUID)
	task.rebuild = ms.Rebuild
	if container != nil {
		task.replaces = container.ID
	}
	task.restart = !ms.Rebuild && status != nil && status.Status != models.MicroserviceStateRunning
	return task
}

// restartsSameContainer reports whether task only starts the stopped container of ms again.
// A change that arrived since the task was queued counts. After a failure the answer is no,
// because the local image can be the reason, and the registry can have a repaired one.
func (pm *ProcessManager) restartsSameContainer(task *ContainerTask, ms *models.Microservice) bool {
	if !task.restart || task.Retries > 0 || ms.Rebuild || GetRestartStuckChecker().RestartNeedsPull(ms.MicroserviceUUID) {
		return false
	}
	container, err := pm.containerManager.GetContainerForMicroservice(ms.MicroserviceUUID)
	if err != nil || container == nil {
		return false
	}
	registry, err := resolveRegistryForMicroservice(pm.microserviceManager, ms)
	if err != nil || registry == nil {
		return false
	}
	return pm.engine.AreMicroserviceAndContainerEqual(container.ID, ms, registry)
}

// shouldContainerBeUpdated determines if a running container needs to be rebuilt.
func (pm *ProcessManager) shouldContainerBeUpdated(ms *models.Microservice, container *engine.Container, status *models.MicroserviceStatus) bool {
	pm.logger.Debug("Start should Container Be Updated")

	if ms.GetIsUpdating() {
		pm.logger.Debugf("Skipping update check for %s — task already in flight", ms.MicroserviceUUID)
		return false
	}

	if ms.Rebuild {
		pm.logger.Debugf("Rebuild requested for %s — bypassing state checks", ms.MicroserviceUUID)
		return true
	}

	switch status.Status {
	case models.MicroserviceStateQueued,
		models.MicroserviceStateUpdating,
		models.MicroserviceStateStuckInRestart:
		return false
	default:
	}

	isNotRunning := status.Status != models.MicroserviceStateRunning
	registry, regErr := resolveRegistryForMicroservice(pm.microserviceManager, ms)
	if regErr != nil {
		pm.logger.Warnf("drift check: %v microservice=%s", regErr, ms.MicroserviceUUID)
	}
	areNotEqual := !pm.engine.AreMicroserviceAndContainerEqual(container.ID, ms, registry)
	isRebuild := ms.Rebuild

	result := isNotRunning || areNotEqual || isRebuild
	pm.logger.Debugf("Finished should Container Be Updated: notRunning=%v configDrifted=%v rebuild=%v → %v",
		isNotRunning, areNotEqual, isRebuild, result)
	return result
}

// stuckInRestartErrorMessage returns the existing error message from the status reporter
// when available (e.g. from Docker/engine), otherwise the static fallback
func stuckInRestartErrorMessage(microserviceUUID, fallback string) string {
	existing := statusreporter.GetInstance().GetProcessManagerStatus().GetMicroserviceStatus(microserviceUUID)
	if existing != nil && existing.ErrorMessage != nil && *existing.ErrorMessage != "" {
		return *existing.ErrorMessage
	}
	return fallback
}

func lookupReporterStatus(uuid string) *models.MicroserviceStatus {
	pmStatus := statusreporter.GetInstance().GetProcessManagerStatus()
	if pmStatus == nil {
		return nil
	}
	return pmStatus.LookupMicroserviceStatus(uuid)
}

func crashDrivenMissing(existing *models.MicroserviceStatus) bool {
	if existing == nil {
		return false
	}
	switch existing.Status {
	case models.MicroserviceStateQueued, models.MicroserviceStateUnknown,
		models.MicroserviceStateDeleted, models.MicroserviceStateMarkedForDeletion:
		return false
	default:
		return true
	}
}

func bumpRestartCount(uuid string) {
	statusreporter.GetInstance().UpdateProcessManagerStatus(func(s *models.ProcessManagerStatus) {
		s.IncrementMicroservicesRestartCount(uuid)
	})
}

func (pm *ProcessManager) recordRestart(uuid string) {
	if GetRestartStuckChecker().RecordIfNew(uuid) {
		bumpRestartCount(uuid)
	}
}

func (pm *ProcessManager) recordFailedStart(uuid string) {
	GetRestartStuckChecker().RecordFailedStart(uuid)
	bumpRestartCount(uuid)
}

func (pm *ProcessManager) recreateSkipReason(ms *models.Microservice) recreateSkip {
	if ms == nil {
		return recreateSkipNone
	}
	checker := GetRestartStuckChecker()
	if ms.Rebuild {
		if checker.RebuildSkipAvailable(ms.MicroserviceUUID) {
			return recreateSkipRebuild
		}
		return recreateSkipNone
	}
	checker.NoteRebuildCleared(ms.MicroserviceUUID)
	if checker.ConsumeCatalogReadySkip(ms.MicroserviceUUID) {
		return recreateSkipCatalogReady
	}
	return recreateSkipNone
}

func (pm *ProcessManager) emitRestartBackoff(uuid, decision string) {
	checker := GetRestartStuckChecker()
	delay := checker.RemainingDelay(uuid)
	pm.emitReconcileDecision(uuid, decision, "restart_backoff", "delaying crash-driven recreate", runtimeops.LevelInfo, map[string]any{
		"consecutiveFailures": checker.ConsecutiveFailures(uuid),
		"delayMs":             delay.Milliseconds(),
	})
	pm.armReconcileDeadline(uuid, delay)
}

func (pm *ProcessManager) syncRuntimeStatus(uuid string, status *models.MicroserviceStatus) {
	statusreporter.GetInstance().UpdateProcessManagerStatus(func(pmStatus *models.ProcessManagerStatus) {
		existing := pmStatus.MicroservicesStatus[uuid]
		if existing != nil && existing.HealthStatus != nil && status.HealthStatus == nil {
			status.HealthStatus = existing.HealthStatus
		}
		syncMicroserviceStatusToReporter(pmStatus, uuid, status)
	})
	maybeResetRestartBackoff(uuid, status)
}

func maybeResetRestartBackoff(uuid string, status *models.MicroserviceStatus) {
	if status != nil && status.Status == models.MicroserviceStateRunning && statusGrace.elapsed(uuid) {
		GetRestartStuckChecker().ResetBackoff(uuid)
	}
}

func shouldForceRecreateFromStatus(status *models.MicroserviceStatus) (bool, string, int32) {
	reason, exitCode := parseCRIReasonAndExitCode(safeErrorMessage(status))
	if engine.IsNonRestartableCRIReason(reason) {
		return true, reason, exitCode
	}
	return false, "", 0
}

func safeErrorMessage(status *models.MicroserviceStatus) string {
	if status == nil || status.ErrorMessage == nil {
		return ""
	}
	return strings.TrimSpace(*status.ErrorMessage)
}

func parseCRIReasonAndExitCode(message string) (string, int32) {
	trimmed := strings.TrimSpace(message)
	if trimmed == "" {
		return "", 0
	}
	reason := ""
	if idx := strings.Index(trimmed, "CRI reason="); idx >= 0 {
		start := idx + len("CRI reason=")
		end := len(trimmed)
		if space := strings.Index(trimmed[start:], " "); space >= 0 {
			end = start + space
		}
		reason = strings.TrimSpace(trimmed[start:end])
	}
	exitCode := int32(0)
	if idx := strings.Index(trimmed, "exitCode="); idx >= 0 {
		start := idx + len("exitCode=")
		end := len(trimmed)
		if space := strings.Index(trimmed[start:], " "); space >= 0 {
			end = start + space
		}
		if parsed, err := strconv.ParseInt(strings.TrimSpace(trimmed[start:end]), 10, 32); err == nil {
			exitCode = int32(parsed)
		}
	}
	return reason, exitCode
}

// deleteRemainingMicroservices deletes containers that are no longer in the latest
// microservices list. It returns the containers that are there afterwards.
func (pm *ProcessManager) deleteRemainingMicroservices() ([]engine.Container, error) {
	pm.logger.Debug("Start delete Remaining Microservices")

	if !pm.microserviceListKnown() {
		// An empty list says nothing here: every microservice of the Controller
		// would lose its running container.
		pm.logger.Debug("Microservices are not loaded yet: no container is removed")
		return pm.engine.GetAllContainers()
	}

	// Get latest and current microservice UUIDs
	latestMicroservices := pm.microserviceManager.GetLatestMicroservices()
	currentMicroservices := pm.microserviceManager.GetCurrentMicroservices()

	latestUUIDs := make(map[string]bool)
	currentUUIDs := make(map[string]bool)

	for _, ms := range latestMicroservices {
		latestUUIDs[ms.MicroserviceUUID] = true
	}
	for _, ms := range currentMicroservices {
		currentUUIDs[ms.MicroserviceUUID] = true
	}

	allContainers, err := pm.engine.GetAllContainers()
	if err != nil {
		return nil, err
	}

	oldAgentUUIDs := make([]string, 0)
	unknownContainerIDs := make([]string, 0)

	cfg := config.GetInstance()

	var cpDep *models.ControlPlaneDeployment
	if item, found, err := store.GetInstance().GetSystemControlPlane(); err == nil && found {
		cpDep = item
	}

	for _, container := range allContainers {
		msUUID := workloadmeta.MicroserviceUIDFromLabels(container.Labels)
		if msUUID == "" {
			continue
		}

		isCurrent := currentUUIDs[msUUID]
		isLatest := latestUUIDs[msUUID]

		removeManagedByUUID, removeUnknownByID := cleanupDecisionForContainer(
			container.Labels,
			container.ID,
			container.Image,
			isCurrent,
			isLatest,
			cfg.WatchdogEnabled,
			cpDep,
		)
		if removeManagedByUUID {
			oldAgentUUIDs = append(oldAgentUUIDs, msUUID)
			continue
		}
		if removeUnknownByID {
			unknownContainerIDs = append(unknownContainerIDs, container.ID)
		}
	}

	// Delete old agent containers
	for _, uuid := range oldAgentUUIDs {
		pm.logger.Infof("Deleting old agent microservice: %s", uuid)
		if err := pm.containerManager.RemoveContainerByMicroserviceUUID(pm.operationContext(uuid), uuid, false, false); err != nil {
			pm.logger.Errorf("Error deleting old agent microservice %s: %v", uuid, err)
			pm.noteCleanupFailed()
		}
	}

	// Delete unknown containers by concrete container ID so watchdog can remove
	// non-iofog containers that don't resolve via microservice UUID lookup.
	for _, containerID := range unknownContainerIDs {
		pm.logger.Infof("Deleting unknown container: %s", containerID)
		if err := pm.containerManager.RemoveContainerByID(pm.operationContext(containerID), containerID, false, false); err != nil {
			pm.logger.Errorf("Error deleting unknown container %s: %v", containerID, err)
			pm.noteCleanupFailed()
		}
	}

	pm.logger.Debug("Finished delete Remaining Microservices")
	if len(oldAgentUUIDs) == 0 && len(unknownContainerIDs) == 0 {
		return allContainers, nil
	}
	return pm.engine.GetAllContainers()
}

// microserviceListKnown reports whether the list of microservices was loaded since the start.
func (pm *ProcessManager) microserviceListKnown() bool {
	source, ok := pm.microserviceManager.(interface{ MicroserviceListKnown() bool })
	return !ok || source.MicroserviceListKnown()
}

func isProcessManagerStatusReportTombstone(status *models.MicroserviceStatus) bool {
	if status == nil {
		return false
	}
	switch status.Status {
	case models.MicroserviceStateDeleted,
		models.MicroserviceStateUnknown,
		models.MicroserviceStateDeleting,
		models.MicroserviceStateMarkedForDeletion:
		return true
	default:
		return false
	}
}

// updateRunningMicroservicesCount updates the count of running managed microservices
// from a list of all containers.
func (pm *ProcessManager) updateRunningMicroservicesCount(containers []engine.Container) {
	pm.logger.Debug("Update running microservice count")

	count := countManagedRunningContainers(containers)

	statusreporter.GetInstance().UpdateProcessManagerStatus(func(status *models.ProcessManagerStatus) {
		status.SetRunningMicroservicesCount(count)
	})
	pm.logger.Debugf("Updated running microservices count: %d", count)
}

func countManagedRunningContainers(containers []engine.Container) int {
	count := 0
	for _, c := range containers {
		if c.State == engine.ContainerStateRunning && workloadmeta.IsManagedByIofog(c.Labels) {
			count++
		}
	}
	return count
}

// updateCurrentMicroservices updates the current microservices list
func (pm *ProcessManager) updateCurrentMicroservices() {
	pm.logger.Debug("Start update current Microservices")

	latestMicroservices := pm.microserviceManager.GetLatestMicroservices()
	currentMicroservices := make([]*models.Microservice, 0)

	for _, ms := range latestMicroservices {
		if !ms.Delete {
			currentMicroservices = append(currentMicroservices, ms)
		}
	}

	pm.microserviceManager.SetCurrentMicroservices(currentMicroservices)
	pm.logger.Debug("Finished update current Microservices")
}

// GetContainerForMicroservice resolves runtime container by microservice UUID.
func (pm *ProcessManager) GetContainerForMicroservice(microserviceUUID string) (*engine.Container, error) {
	if pm.containerManager == nil {
		return nil, errors.New("process manager is not initialized")
	}
	return pm.containerManager.GetContainerForMicroservice(microserviceUUID)
}

// GetContainerByID resolves one container by concrete container id.
func (pm *ProcessManager) GetContainerByID(containerID string) (*engine.Container, error) {
	if pm.engine == nil {
		return nil, errors.New("process manager engine is not initialized")
	}
	return pm.engine.GetContainerByID(containerID)
}

func decodeLocalDeployManifest(manifestYAML string) (*models.LocalDeployManifest, error) {
	doc := &models.LocalDeployManifest{}
	dec := yaml.NewDecoder(strings.NewReader(manifestYAML))
	dec.KnownFields(true)
	if err := dec.Decode(doc); err != nil {
		return nil, fmt.Errorf("invalid persisted manifest: %w", err)
	}
	if err := doc.Validate(); err != nil {
		return nil, fmt.Errorf("invalid persisted manifest: %w", err)
	}
	return doc, nil
}

func (pm *ProcessManager) resolveMicroserviceForLifecycle(microserviceUUID string) (*models.Microservice, error) {
	if pm.microserviceManager != nil {
		if ms := pm.microserviceManager.FindLatestMicroserviceByUUID(microserviceUUID); ms != nil {
			return ms, nil
		}
	}
	item, err := store.GetInstance().GetLocalWorkload(microserviceUUID)
	if err != nil || item == nil {
		return nil, errors.New("microservice spec not found")
	}
	doc, err := decodeLocalDeployManifest(item.ManifestYAML)
	if err != nil {
		return nil, err
	}
	image := doc.ManifestImage()
	localMS := models.BuildMicroserviceFromLocalManifest(doc, item.LocalUUID, image)
	if doc.Spec.Registry != nil {
		if reg, regErr := store.GetInstance().GetLocalRegistry(*doc.Spec.Registry); regErr == nil && reg != nil {
			localMS.RegistryID = reg.ID
		}
	}
	return localMS, nil
}

func (pm *ProcessManager) shouldRecreateForStatus(status *models.MicroserviceStatus) bool {
	if force, _, _ := shouldForceRecreateFromStatus(status); force {
		return true
	}
	return status != nil && status.Status == models.MicroserviceStateExiting
}

func (pm *ProcessManager) recreateMicroservice(microserviceUUID string, pullImage bool) (string, error) {
	if pm.containerManager == nil {
		return "", errors.New("process manager is not initialized")
	}
	ms, err := pm.resolveMicroserviceForLifecycle(microserviceUUID)
	if err != nil {
		return "", err
	}
	var managedMS *models.Microservice
	if pm.microserviceManager != nil {
		managedMS = pm.microserviceManager.FindLatestMicroserviceByUUID(microserviceUUID)
	}
	if managedMS != nil {
		managedMS.SetIsUpdating(true)
		defer managedMS.SetIsUpdating(false)
		statusreporter.GetInstance().UpdateProcessManagerStatus(func(s *models.ProcessManagerStatus) {
			s.SetMicroservicesState(microserviceUUID, models.MicroserviceStateUpdating)
		})
	}
	recreate := pm.containerManager.RecreateContainer
	if managedMS == nil {
		recreate = pm.recreateLocalContainer
	}
	// The create ends a requested rebuild, so it must also pull the image.
	pullImage = pullImage || ms.Rebuild
	newID, err := recreate(pm.operationContext(microserviceUUID), ms, RecreateOptions{PullImage: pullImage})
	if err != nil {
		return "", err
	}
	pm.updateLocalContainerAfterRecreate(microserviceUUID, newID)
	return newID, nil
}

func (pm *ProcessManager) recreateLocalDeployment(item *models.LocalDeployedMicroservice, pullImage bool, now int64) error {
	if pm.recreateLocalDeploymentFn != nil {
		return pm.recreateLocalDeploymentFn(item, pullImage, now)
	}
	if pm.containerManager == nil {
		err := errors.New("process manager is not initialized")
		pm.bumpLocalFailure(item, err, "failed")
		return err
	}
	ms, err := pm.resolveMicroserviceForLifecycle(item.LocalUUID)
	if err != nil {
		pm.bumpLocalFailure(item, err, "failed")
		return err
	}
	if existing, lookupErr := pm.containerManager.GetContainerForMicroservice(item.LocalUUID); lookupErr == nil && existing == nil && pm.volumeHeld(ms) {
		pm.noteLocalVolumeHold(item)
		return errVolumeInUse
	}
	newID, err := pm.recreateLocalContainer(pm.reconcileOperationContext(item.LocalUUID), ms, RecreateOptions{PullImage: pullImage})
	if err != nil {
		if errors.Is(err, ErrLocalMicroserviceRemoved) {
			return err
		}
		if errors.Is(err, engine.ErrReconcilePaused) {
			pauseLocalLaunch(item, now)
			return err
		}
		if errors.Is(err, errVolumeInUse) {
			pm.noteLocalVolumeHold(item)
			return err
		}
		if isImagePullMiss(err) {
			up := false
			if live, liveErr := pm.containerManager.GetContainerForMicroservice(item.LocalUUID); liveErr == nil && live != nil {
				up = true
			}
			pm.noteLocalImagePullMiss(item, localDesiredImage(item), err, up)
			item.LastTransitionAt = now
			return err
		}
		pm.bumpLocalFailure(item, err, "failed")
		return err
	}
	item.ContainerID = newID
	item.RuntimeState = "running"
	item.State = item.RuntimeState
	item.ObservedGeneration = item.Generation
	item.FailureCount = 0
	item.LastTransitionAt = now
	if pm.engine != nil {
		if sandboxID, sbErr := pm.engine.GetContainerSandboxID(newID); sbErr == nil && sandboxID != "" {
			_ = store.GetInstance().UpsertRuntimeContainerRef(item.LocalUUID, store.RuntimeScopeLocal, newID, sandboxID)
		}
	}
	return persistLocalWorkloadIfPresent(item)
}

func (pm *ProcessManager) updateLocalContainerAfterRecreate(microserviceUUID, containerID string) {
	item, err := store.GetInstance().GetLocalWorkload(microserviceUUID)
	if err != nil || item == nil {
		return
	}
	item.ContainerID = containerID
	item.RuntimeState = "running"
	item.State = item.RuntimeState
	item.LastTransitionAt = time.Now().Unix()
	_ = persistLocalWorkloadIfPresent(item)
	if pm.engine != nil {
		if sandboxID, sbErr := pm.engine.GetContainerSandboxID(containerID); sbErr == nil && sandboxID != "" {
			_ = store.GetInstance().UpsertRuntimeContainerRef(microserviceUUID, store.RuntimeScopeLocal, containerID, sandboxID)
		}
	}
}

// StartMicroservice starts a runtime microservice container. It waits while Edgelet or
// another command replaces the container.
func (pm *ProcessManager) StartMicroservice(microserviceUUID string) error {
	unlock, _, err := pm.lockForCommand(microserviceUUID)
	if err != nil {
		return err
	}
	defer func() { unlock(err) }()
	err = pm.startMicroservice(microserviceUUID)
	return err
}

// startMicroservice is StartMicroservice for a caller that holds the replacement lock.
func (pm *ProcessManager) startMicroservice(microserviceUUID string) error {
	if pm.containerManager == nil {
		return errors.New("process manager is not initialized")
	}
	ctx := pm.operationContext(microserviceUUID)

	container, err := pm.containerManager.GetContainerForMicroservice(microserviceUUID)
	if err != nil {
		return err
	}
	if container == nil {
		if ms, resolveErr := pm.resolveMicroserviceForLifecycle(microserviceUUID); resolveErr == nil && pm.deferVolumeCreate(ms, nil) {
			return errVolumeInUse
		}
		_, err := pm.recreateMicroservice(microserviceUUID, true)
		return err
	}
	if pm.engine == nil {
		return errors.New("process manager engine is not initialized")
	}

	status, err := pm.engine.GetContainerStatus(container.ID, microserviceUUID)
	if err != nil {
		return err
	}
	if status.Status == models.MicroserviceStateRunning {
		return nil
	}
	if ms, resolveErr := pm.resolveMicroserviceForLifecycle(microserviceUUID); resolveErr == nil && pm.deferVolumeCreate(ms, status) {
		return errVolumeInUse
	}
	if engine.SupportsInPlaceRestart(pm.engineName) {
		return pm.containerManager.StartContainerByMicroserviceUUID(ctx, microserviceUUID)
	}
	if pm.shouldRecreateForStatus(status) {
		_, err := pm.recreateMicroservice(microserviceUUID, false)
		return err
	}

	startErr := pm.containerManager.StartContainerByMicroserviceUUID(ctx, microserviceUUID)
	if startErr == nil {
		return nil
	}
	if _, ok := engine.IsNonRestartableContainerError(startErr); ok {
		_, err := pm.recreateMicroservice(microserviceUUID, false)
		return err
	}
	return startErr
}

// StopMicroservice stops a runtime microservice container.
func (pm *ProcessManager) StopMicroservice(microserviceUUID string) error {
	if pm.containerManager == nil {
		return errors.New("process manager is not initialized")
	}
	return pm.containerManager.StopContainerByMicroserviceUUID(pm.operationContext(microserviceUUID), microserviceUUID)
}

// KillMicroservice sends a forceful kill signal to a runtime microservice container.
func (pm *ProcessManager) KillMicroservice(microserviceUUID string) error {
	if pm.containerManager == nil {
		return errors.New("process manager is not initialized")
	}
	return pm.containerManager.KillContainerByMicroserviceUUID(pm.operationContext(microserviceUUID), microserviceUUID)
}

// RestartMicroservice performs stop then start for a runtime microservice container. It
// waits while Edgelet or another command replaces the container. If the microservice then
// runs in a new container, it has been restarted and is not restarted again.
func (pm *ProcessManager) RestartMicroservice(microserviceUUID string) error {
	before := pm.containerID(microserviceUUID)
	unlock, waited, err := pm.lockForCommand(microserviceUUID)
	if err != nil {
		return err
	}
	defer func() { unlock(err) }()
	if waited {
		if id := pm.runsInNewContainer(microserviceUUID, before); id != "" {
			pm.updateLocalContainerAfterRecreate(microserviceUUID, id)
			return nil
		}
	}
	if err = pm.StopMicroservice(microserviceUUID); err != nil {
		return err
	}
	if engine.SupportsInPlaceRestart(pm.engineName) {
		err = pm.startMicroservice(microserviceUUID)
		return err
	}
	_, err = pm.recreateMicroservice(microserviceUUID, false)
	return err
}

// RemoveMicroservice removes a runtime microservice container.
func (pm *ProcessManager) RemoveMicroservice(microserviceUUID string) error {
	if pm.containerManager == nil {
		return errors.New("process manager is not initialized")
	}
	return pm.containerManager.RemoveContainerByMicroserviceUUID(pm.operationContext(microserviceUUID), microserviceUUID, false, false)
}

// RemoveLocalMicroservice removes the container of a locally deployed microservice.
// It finds the container by microservice, because the stored container ID can name
// a container that has been replaced. The stored container is removed as well.
// The record must be marked as deleted before the call.
func (pm *ProcessManager) RemoveLocalMicroservice(microserviceUUID, storedContainerID string) error {
	microserviceUUID = strings.TrimSpace(microserviceUUID)
	id := strings.TrimSpace(storedContainerID)
	pm.removedLocalMicroservices.Store(microserviceUUID, struct{}{})
	err := pm.RemoveMicroservice(microserviceUUID)
	if id != "" {
		err = errors.Join(err, pm.RemoveContainerByContainerID(id))
	}
	if err == nil || pm.containerManager == nil {
		return err
	}
	// An error is harmless when no container is left, for example when another removal was faster.
	if container, lookupErr := pm.containerManager.GetContainerForMicroservice(microserviceUUID); lookupErr != nil || container != nil {
		return err
	}
	if id != "" {
		if container, lookupErr := pm.GetContainerByID(id); lookupErr != nil || container != nil {
			return err
		}
	}
	return nil
}

// ErrLocalMicroserviceRemoved means that a local microservice was removed while its
// container was being created.
var ErrLocalMicroserviceRemoved = errors.New("microservice was removed")

// LocalMicroserviceRemovalRequested reports whether a removal of the microservice began
// since Edgelet started. Its UUID is not used again.
func (pm *ProcessManager) LocalMicroserviceRemovalRequested(microserviceUUID string) bool {
	_, ok := pm.removedLocalMicroservices.Load(strings.TrimSpace(microserviceUUID))
	return ok
}

// localMicroserviceRemoved reports whether the record of a local microservice is gone
// or marked as deleted. A store error is not a removal.
func localMicroserviceRemoved(microserviceUUID string) bool {
	item, err := store.GetInstance().GetLocalWorkload(strings.TrimSpace(microserviceUUID))
	if err != nil {
		return errors.Is(err, sql.ErrNoRows)
	}
	return strings.EqualFold(strings.TrimSpace(item.DesiredState), "deleted")
}

// recreateLocalContainer replaces the container of a local microservice. A removal marks
// the record as deleted before it looks for the container. So either the removal finds
// the new container, or this function sees the mark and removes the container itself.
func (pm *ProcessManager) recreateLocalContainer(ctx context.Context, ms *models.Microservice, opts RecreateOptions) (string, error) {
	item, err := store.GetInstance().GetLocalWorkload(ms.MicroserviceUUID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && strings.EqualFold(strings.TrimSpace(item.DesiredState), "deleted")) {
		return "", ErrLocalMicroserviceRemoved
	}
	newID, err := pm.containerManager.RecreateContainer(ctx, ms, opts)
	if localMicroserviceRemoved(ms.MicroserviceUUID) {
		if newID == "" {
			newID = ms.ContainerID
		}
		pm.FinishLocalMicroserviceRemoval(item, newID)
		return "", ErrLocalMicroserviceRemoved
	}
	return newID, err
}

// FinishLocalMicroserviceRemoval removes a container that was created while its local
// microservice was being removed. When the record is back, or the container stays,
// the record says deleting and the next reconcile finishes the removal.
func (pm *ProcessManager) FinishLocalMicroserviceRemoval(item *models.LocalDeployedMicroservice, containerID string) {
	if item == nil {
		return
	}
	uuid := strings.TrimSpace(item.LocalUUID)
	containerID = strings.TrimSpace(containerID)
	// A redeploy deletes and rewrites its own record. Only a requested removal may end it.
	requested := pm.LocalMicroserviceRemovalRequested(uuid)
	// Store the removal first, so that no reconcile restarts the container while it stops.
	if stored := loadLocalWorkload(uuid); requested && stored != nil {
		pm.storeLocalRemoval(stored, containerID)
	}
	if containerID != "" && pm.containerManager != nil {
		pm.logger.Infof("Local microservice %s was removed while its container was created; removing container %s", uuid, containerID)
		if err := pm.containerManager.RemoveContainerRuntimeForEngineSwitch(pm.operationContext(uuid), containerID); err != nil {
			if container, lookupErr := pm.GetContainerByID(containerID); lookupErr != nil || container != nil {
				pm.logger.Warnf("Container %s of removed microservice %s is still there: %v", containerID, uuid, err)
				if requested {
					pm.storeLocalRemoval(item, containerID)
				}
			}
		}
	}
	if requested {
		pm.markReconcile(uuid)
	}
}

func (pm *ProcessManager) storeLocalRemoval(item *models.LocalDeployedMicroservice, containerID string) {
	pending := *item
	nowSec := time.Now().Unix()
	pending.DesiredState = "deleted"
	pending.RuntimeState = "deleting"
	pending.State = pending.RuntimeState
	pending.ContainerID = containerID
	pending.DeletedAt = &nowSec
	pending.LastTransitionAt = nowSec
	pending.Generation++
	if err := store.GetInstance().UpsertLocalWorkload(&pending); err != nil {
		pm.logger.Warnf("Store the removal of microservice %s: %v", pending.LocalUUID, err)
	}
}

// RemoveContainerByContainerID removes a runtime container by concrete container id.
func (pm *ProcessManager) RemoveContainerByContainerID(containerID string) error {
	if pm.containerManager == nil {
		return errors.New("process manager is not initialized")
	}
	err := pm.containerManager.RemoveContainerByID(pm.operationContext(containerID), containerID, false, false)
	if containerAlreadyRemoved(err) {
		return nil
	}
	return err
}

func containerAlreadyRemoved(err error) bool {
	if err == nil {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not found") ||
		strings.Contains(msg, "no such container") ||
		strings.Contains(msg, "already in removing")
}

// GetMicroserviceUUIDForContainer derives a microservice selector from a container.
func (pm *ProcessManager) GetMicroserviceUUIDForContainer(container engine.Container) string {
	if pm.engine == nil {
		return ""
	}
	return pm.engine.GetContainerMicroserviceUUID(container)
}

// ListImages returns local runtime images from the active engine.
func (pm *ProcessManager) ListImages() ([]engine.ImageInfo, error) {
	if pm.engine == nil {
		return nil, errors.New("process manager engine is not initialized")
	}
	return pm.engine.ListImages(context.Background())
}

// PullImage pulls an image using optional registry credentials and platform selector.
func (pm *ProcessManager) PullImage(imageRef string, registry *models.Registry, platform string) error {
	if err := models.RequireOCIForImagePull(registry); err != nil {
		return err
	}
	if pm.engine == nil {
		return errors.New("process manager engine is not initialized")
	}
	return pullImageUntilStop(pm.ctx, pm.engine, imageRef, registry, &engine.PullImageOptions{Platform: platform})
}

// PullImageWithProgress pulls an image and reports progress percent when available.
func (pm *ProcessManager) PullImageWithProgress(imageRef string, registry *models.Registry, platform string, onProgress func(float32)) error {
	if err := models.RequireOCIForImagePull(registry); err != nil {
		return err
	}
	if pm.engine == nil {
		return errors.New("process manager engine is not initialized")
	}
	return pullImageUntilStop(pm.ctx, pm.engine, imageRef, registry, &engine.PullImageOptions{
		Platform:         platform,
		ProgressCallback: onProgress,
	})
}

// LoadImageFromPath imports an image archive from daemon-local path.
func (pm *ProcessManager) LoadImageFromPath(path string) ([]engine.LoadedImage, error) {
	if pm.engine == nil {
		return nil, errors.New("process manager engine is not initialized")
	}
	return pm.engine.LoadImageFromPath(context.Background(), path)
}

// RemoveImage removes an image by ID or name reference.
func (pm *ProcessManager) RemoveImage(selector string) error {
	if pm.engine == nil {
		return errors.New("process manager engine is not initialized")
	}
	return pm.engine.DeleteImage(context.Background(), selector)
}

// PruneDanglingImages prunes dangling images.
func (pm *ProcessManager) PruneDanglingImages() (*engine.ImagePruneReport, error) {
	if pm.engine == nil {
		return nil, errors.New("process manager engine is not initialized")
	}
	return pm.engine.PruneDangling(context.Background())
}

// PruneContainers prunes stopped/orphaned containers.
func (pm *ProcessManager) PruneContainers() (*engine.ContainerPruneReport, error) {
	if pm.engine == nil {
		return nil, errors.New("process manager engine is not initialized")
	}
	return pm.engine.PruneContainers(context.Background())
}

// PruneVolumes prunes unused/orphaned volume artifacts.
func (pm *ProcessManager) PruneVolumes() (*engine.VolumePruneReport, error) {
	if pm.engine == nil {
		return nil, errors.New("process manager engine is not initialized")
	}
	return pm.engine.PruneVolumes(context.Background())
}

// ListAllContainers returns every listed container from the active engine.
func (pm *ProcessManager) ListAllContainers() ([]engine.Container, error) {
	if pm == nil || pm.engine == nil {
		return nil, errors.New("process manager engine is not initialized")
	}
	return pm.engine.GetAllContainers()
}

// InspectContainerRaw returns full engine-native inspect payload for a container.
func (pm *ProcessManager) InspectContainerRaw(containerID string) (map[string]any, error) {
	if pm.engine == nil {
		return nil, errors.New("process manager engine is not initialized")
	}
	return pm.engine.InspectContainerRaw(containerID)
}

// GetContainerSandboxID returns the pause / sandbox id for a workload container.
func (pm *ProcessManager) GetContainerSandboxID(containerID string) (string, error) {
	if pm.engine == nil {
		return "", errors.New("process manager engine is not initialized")
	}
	return pm.engine.GetContainerSandboxID(containerID)
}

// LaunchLocalMicroservice creates and starts a locally deployed microservice.
func (pm *ProcessManager) LaunchLocalMicroservice(ms *models.Microservice, registry *models.Registry, hostIP string) (string, error) {
	return pm.LaunchLocalMicroserviceWithProgress(ms, registry, hostIP, nil)
}

// LaunchLocalMicroserviceWithProgress creates and starts a locally deployed microservice
// while reporting stage transitions.
func (pm *ProcessManager) LaunchLocalMicroserviceWithProgress(ms *models.Microservice, registry *models.Registry, hostIP string, progress LocalDeployProgressCallback) (string, error) {
	if pm.engine == nil {
		return "", errors.New("process manager engine is not initialized")
	}
	if ms == nil {
		return "", errors.New("microservice is nil")
	}
	return pm.withLocalLaunchLock(ms.MicroserviceUUID, func() (string, error) {
		return pm.launchLocalMicroserviceWithProgressLocked(ms, registry, hostIP, progress)
	})
}

func (pm *ProcessManager) launchLocalMicroserviceWithProgressLocked(ms *models.Microservice, registry *models.Registry, hostIP string, progress LocalDeployProgressCallback) (string, error) {
	if err := pm.gateLocalCatalog(ms); err != nil {
		return "", err
	}
	if pm.volumeHeld(ms) {
		pm.noteVolumeInUse(ms.MicroserviceUUID)
		return "", errVolumeInUse
	}
	if strings.TrimSpace(hostIP) == "" {
		hostIP = network.GetInstance().GetCurrentIPAddress()
	}
	if registry != nil {
		if err := models.RequireOCIForImagePull(registry); err != nil {
			return "", err
		}
		emitLocalDeployProgress(progress, "pulling", "resolving and preparing image")
		pullRef, lookupRefs, fromCache := imageref.ResolveForRegistry(ms.ImageName, registry.URL)
		pullSucceeded := false
		var pullErr error
		opts := &engine.PullImageOptions{Platform: msPlatform(ms)}
		if !fromCache {
			pullCtx, pullDone := pm.ctx, func() {}
			if ms.IsController {
				pullCtx, pullDone = pm.controlPlanePullContext()
			}
			err := pullImageUntilStop(pullCtx, pm.engine, pullRef, registry, opts)
			pullDone()
			if err != nil {
				if errors.Is(err, engine.ErrReconcilePaused) {
					return "", err
				}
				pullErr = err
				pm.logger.Warnf("local pull failed for %s, continuing with cache: %v", pullRef, err)
			} else {
				pullSucceeded = true
			}
		}
		registryURL, lookupFromCache := imageref.MatchParamsOptional(registry.URL)
		matchedRef := ""
		for _, ref := range lookupRefs {
			exists, err := pm.engine.FindLocalImage(ref, registryURL, lookupFromCache)
			if err != nil {
				return "", err
			}
			if exists {
				matchedRef = ref
				break
			}
		}
		if matchedRef == "" {
			if pullErr == nil {
				pullErr = fmt.Errorf("image not found in local cache for refs: %v", lookupRefs)
			}
			return "", newImagePullMiss(pullRef, pullErr)
		}
		if pullSucceeded {
			ms.RunImage = pullRef
		} else {
			ms.RunImage = matchedRef
		}
		ms.SourceImage = pullRef
	}
	emitLocalDeployProgress(progress, "creating", "creating container")
	containerID, err := pm.engine.CreateContainer(ms, hostIP)
	if err != nil {
		return "", err
	}
	if sandboxID, _ := pm.engine.GetContainerSandboxID(containerID); sandboxID != "" {
		_ = store.GetInstance().UpsertRuntimeContainerRef(ms.MicroserviceUUID, store.RuntimeScopeLocal, containerID, sandboxID)
	}
	emitLocalDeployProgress(progress, "starting", "starting container")
	if err := pm.engine.StartContainer(containerID); err != nil {
		_ = pm.engine.RemoveContainer(containerID, false)
		_ = store.GetInstance().DeleteRuntimeContainerRef(ms.MicroserviceUUID, store.RuntimeScopeLocal)
		return "", fmt.Errorf("failed to start local microservice runtime: %w", err)
	}
	return containerID, nil
}

// TailMicroserviceLogs returns bounded logs for one runtime microservice.
func (pm *ProcessManager) TailMicroserviceLogs(microserviceUUID string, cfg *engine.TailConfig) ([]map[string]any, error) {
	container, err := pm.GetContainerForMicroservice(microserviceUUID)
	if err != nil {
		return nil, err
	}
	if container == nil {
		return nil, fmt.Errorf("container not found for microservice: %s", microserviceUUID)
	}
	handler := &collectLogTailHandler{
		entries: make([]collectedLogLine, 0),
		done:    make(chan struct{}),
	}
	sessionID := fmt.Sprintf("edgeletapi-log-%d", time.Now().UnixNano())
	if err := pm.engine.TailContainerLogs(container.ID, sessionID, microserviceUUID, handler, cfg); err != nil {
		return nil, err
	}
	// Some engines stream bounded logs asynchronously; wait for completion so
	// non-follow requests return collected lines instead of racing empty output.
	select {
	case <-handler.done:
	case <-time.After(5 * time.Second):
	}
	if handler.err != nil {
		return nil, handler.err
	}
	result := make([]map[string]any, 0, len(handler.entries))
	for _, item := range handler.entries {
		result = append(result, map[string]any{
			"ts":     item.ts,
			"stream": item.stream,
			"line":   item.line,
		})
	}
	return result, nil
}

// StreamMicroserviceLogs streams logs for one runtime microservice using the provided tail handler.
func (pm *ProcessManager) StreamMicroserviceLogs(microserviceUUID string, cfg *engine.TailConfig, handler engine.LogTailHandler) error {
	if pm.engine == nil {
		return errors.New("process manager engine is not initialized")
	}
	if handler == nil {
		return errors.New("log tail handler is nil")
	}
	container, err := pm.GetContainerForMicroservice(microserviceUUID)
	if err != nil {
		return err
	}
	if container == nil {
		return fmt.Errorf("container not found for microservice: %s", microserviceUUID)
	}
	sessionID := fmt.Sprintf("edgeletapi-log-stream-%d", time.Now().UnixNano())
	return pm.engine.TailContainerLogs(container.ID, sessionID, microserviceUUID, handler, cfg)
}

// ExecSessionCallbackInterface defines the interface for exec session callbacks
type ExecSessionCallbackInterface interface {
	GetStdinReader() io.Reader
	GetStdoutWriter() io.Writer
	GetStderrWriter() io.Writer
	OnComplete()
	OnError(err error)
	IsRunning() bool
}

type collectedLogLine struct {
	ts     string
	stream string
	line   string
}

type collectLogTailHandler struct {
	mu      sync.Mutex
	entries []collectedLogLine
	err     error
	done    chan struct{}
	once    sync.Once
}

func (h *collectLogTailHandler) OnLogLine(_, _ string, line []byte, st engine.StreamType) {
	stream := "stdout"
	if st == engine.Stderr {
		stream = "stderr"
	}
	h.mu.Lock()
	h.entries = append(h.entries, collectedLogLine{
		ts:     time.Now().UTC().Format(time.RFC3339Nano),
		stream: stream,
		line:   string(line),
	})
	h.mu.Unlock()
}

func (h *collectLogTailHandler) OnComplete(_ string) {
	h.once.Do(func() {
		close(h.done)
	})
}

func (h *collectLogTailHandler) OnError(_ string, err error) {
	h.mu.Lock()
	h.err = err
	h.mu.Unlock()
	h.once.Do(func() {
		close(h.done)
	})
}

// CreateExecSession creates and starts an exec session for a microservice.
// Legacy field-agent path — returns the runtime exec id (not wire sessionId).
// Prefer CreateControllerExecSession / CreateLocalExecSession for Plan 23 multi-session exec.
func (pm *ProcessManager) CreateExecSession(microserviceUUID string, command []string, callback ExecSessionCallbackInterface) (string, error) {
	pm.logger.Infof("Creating exec session for microservice: %s", microserviceUUID)

	container, err := pm.containerManager.GetContainerForMicroservice(microserviceUUID)
	if err != nil {
		return "", fmt.Errorf("failed to get container: %w", err)
	}
	if container == nil {
		return "", fmt.Errorf("container not found for microservice: %s", microserviceUUID)
	}

	sessionID := uuid.NewString()
	execIDHint := runtimeExecIDController(container.ID, sessionID)
	engineExecID, err := pm.prepareAndCreateExec(container.ID, execIDHint, command, true)
	if err != nil {
		return "", err
	}
	pm.launchExecSessionIO(engineExecID, callback)
	pm.logger.Infof("Exec session started: %s for microservice: %s", engineExecID, microserviceUUID)
	return engineExecID, nil
}

// GetExecSessionStatus reports whether the exec process identified by execID is running.
func (pm *ProcessManager) GetExecSessionStatus(execID string) (any, error) {
	running, err := pm.engine.GetExecSessionStatus(execID)
	if err != nil {
		return nil, err
	}
	return running, nil
}

// GetExecSessionExitCode returns the exit status for completed exec sessions.
func (pm *ProcessManager) GetExecSessionExitCode(execID string) (int, error) {
	return pm.engine.GetExecSessionExitCode(execID)
}

// ResizeExecSession resizes a running tty exec session.
func (pm *ProcessManager) ResizeExecSession(execID string, cols, rows uint32) error {
	return pm.engine.ResizeExecSession(execID, cols, rows)
}

// StopExecSession kills and deregisters the exec process in the engine.
// Called when the controller closes the WebSocket so the exec ID can be reused.
func (pm *ProcessManager) StopExecSession(_ string, execID string) error {
	return pm.engine.StopExecSession(execID)
}

func msPlatform(ms *models.Microservice) string {
	if ms == nil || ms.Platform == nil {
		return ""
	}
	return strings.TrimSpace(*ms.Platform)
}
