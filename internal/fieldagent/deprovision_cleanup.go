package fieldagent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/processmanager"
	"github.com/eclipse-iofog/edgelet/internal/serviceaccount"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
)

const (
	pendingDeprovisionFile = "deprovision-pending.json"

	provisioningLockPoll = 100 * time.Millisecond
	// resumeEngineWarnAfter is when a resumed cleanup that waits for the container
	// engine logs a warning.
	resumeEngineWarnAfter = 60 * time.Second
)

// provisioningLockTimeout stays below the CLI's 60-second request limit, so that the
// caller gets the reason instead of a timeout.
var provisioningLockTimeout = 45 * time.Second

// ErrProvisioningBusy is returned by Provision when an earlier provision or
// deprovision did not end in time. The provisioning key was not used.
var ErrProvisioningBusy = errors.New("provisioning is busy")

// pendingDeprovision records a deprovision until its cleanup has ended, so that a
// daemon stop in between does not leave workloads, secrets or volumes behind.
type pendingDeprovision struct {
	IOFogUUID     string `json:"iofogUuid"`
	PreserveLocal bool   `json:"preserveLocal"`
	PurgeVolumes  bool   `json:"purgeVolumes"`
}

func (fa *FieldAgent) pendingDeprovisionPath() string {
	return filepath.Join(fa.config.DiskDirectory, pendingDeprovisionFile)
}

func (fa *FieldAgent) writePendingDeprovision(pending pendingDeprovision) error {
	data, err := json.Marshal(pending)
	if err != nil {
		return err
	}
	path := fa.pendingDeprovisionPath()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (fa *FieldAgent) readPendingDeprovision() (*pendingDeprovision, error) {
	data, err := os.ReadFile(fa.pendingDeprovisionPath()) // #nosec G304 -- fixed name in the agent's data directory
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var pending pendingDeprovision
	if err := json.Unmarshal(data, &pending); err != nil {
		return nil, err
	}
	return &pending, nil
}

func (fa *FieldAgent) removePendingDeprovision() error {
	if err := os.Remove(fa.pendingDeprovisionPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (fa *FieldAgent) isStopping() bool {
	return fa.stopping.Load() || (fa.ctx != nil && fa.ctx.Err() != nil)
}

// lockProvisioning takes provisioningMu, waiting for an earlier provision,
// deprovision or deprovision cleanup to end.
func (fa *FieldAgent) lockProvisioning() error {
	deadline := time.Now().Add(provisioningLockTimeout)
	for waiting := false; ; time.Sleep(provisioningLockPoll) {
		locked := fa.provisioningMu.TryLock()
		// Checked after the lock: a cleanup that the stop interrupted has released it.
		if fa.isStopping() {
			if locked {
				fa.provisioningMu.Unlock()
			}
			return fmt.Errorf("%w: the daemon is stopping, try again after it has started", ErrProvisioningBusy)
		}
		if locked {
			return nil
		}
		if !waiting {
			waiting = true
			logging.LogInfo(moduleName, "Provisioning waits for an earlier provision or deprovision to end")
		}
		if time.Now().After(deadline) {
			if fa.deprovisionCleanupActive.Load() {
				if fa.getProcessManager() == nil {
					return fmt.Errorf("%w: cleanup of the previous deprovision is still running and waits for the container engine, try again when the engine is ready", ErrProvisioningBusy)
				}
				return fmt.Errorf("%w: cleanup of the previous deprovision is still running, try again in a moment", ErrProvisioningBusy)
			}
			return fmt.Errorf("%w: another provision or deprovision is still running, try again in a moment", ErrProvisioningBusy)
		}
	}
}

func (fa *FieldAgent) endDeprovisionCleanup() {
	fa.deprovisionCleanupActive.Store(false)
	fa.provisioningMu.Unlock()
}

func (fa *FieldAgent) getProcessManager() *processmanager.ProcessManager {
	fa.mu.RLock()
	defer fa.mu.RUnlock()
	return fa.processManager
}

// runDeprovisionCleanup removes what the deprovisioned node left behind. It returns
// false when the daemon began to stop first; the pending record then stays and the
// next start runs the cleanup again. The caller holds provisioningMu.
func (fa *FieldAgent) runDeprovisionCleanup(pending pendingDeprovision) bool {
	preserveLocal := pending.PreserveLocal
	pm := fa.getProcessManager()

	// For scope=all, purge persisted local desired-state first so local reconciler
	// cannot recreate workloads while cleanup is still in progress.
	fa.clearSQLiteCacheTablesOnDeprovision(preserveLocal)

	// Stop running microservices
	if pm != nil {
		func() {
			defer func() {
				if r := recover(); r != nil {
					logging.LogError(moduleName, "Error stopping running microservices", fmt.Errorf("%v", r))
				}
			}()
			if err := pm.StopRunningMicroservicesWithScope(pending.IOFogUUID, true, !preserveLocal); err != nil {
				logging.LogError(moduleName, "Error stopping running microservices", err)
			}
		}()
	}
	if fa.isStopping() {
		return fa.interruptedDeprovisionCleanup()
	}

	// Lite all-scope deprovision: prune residual containers after workload removal.
	// Do not prune persistent VOLUME data here.
	fa.clearLiteRuntimeArtifactsOnDeprovision(preserveLocal, func() error {
		if pm == nil {
			return nil
		}
		_, err := pm.PruneContainers()
		return err
	})

	// Persistent VOLUME trees under volumes/data and volumes/shared stay unless
	// the operator asked to purge workload claims. Ledger rows keep
	// unreferenced_at NULL so re-provision remounts the same host paths
	// and orphan prune does not start a grace clock.
	fa.applyDeprovisionVolumePolicy(preserveLocal, pending.PurgeVolumes)

	// Clear service-account token projections and metadata.
	serviceaccount.GetInstance().Clear()

	fa.resetControllerRegisterState()

	// Run again after runtime cleanup for best-effort convergence.
	fa.clearSQLiteCacheTablesOnDeprovision(preserveLocal)

	fa.notifyModulesAfterDeprovision()

	if fa.isStopping() {
		return fa.interruptedDeprovisionCleanup()
	}
	if err := fa.removePendingDeprovision(); err != nil {
		logging.LogWarn(moduleName, fmt.Sprintf("Failed to remove the deprovision record: %v", err))
	}
	return true
}

func (fa *FieldAgent) interruptedDeprovisionCleanup() bool {
	logging.LogInfo(moduleName, "Deprovision cleanup interrupted by the daemon stop; it continues at the next start")
	return false
}

// notifyModulesAfterDeprovision tells the other modules that nothing is desired anymore.
func (fa *FieldAgent) notifyModulesAfterDeprovision() {
	defer func() {
		if r := recover(); r != nil {
			logging.LogWarn(moduleName, fmt.Sprintf("Some module notifications failed during deprovisioning: %v", r))
		}
	}()
	logging.LogDebug(moduleName, "Notifying modules after configuration update")
	// A resumed cleanup can run while the supervisor still sets the callbacks.
	fa.mu.RLock()
	onMicroservices, onRegistries, onConfigs := fa.onMicroservicesUpdate, fa.onRegistriesUpdate, fa.onConfigsUpdate
	fa.mu.RUnlock()
	if onMicroservices != nil {
		if err := onMicroservices([]*models.Microservice{}); err != nil {
			logging.LogWarn(moduleName, fmt.Sprintf("Error notifying microservices update: %v", err))
		}
	}
	if onRegistries != nil {
		if err := onRegistries([]*models.Registry{}); err != nil {
			logging.LogWarn(moduleName, fmt.Sprintf("Error notifying registries update: %v", err))
		}
	}
	if onConfigs != nil {
		if err := onConfigs(nil); err != nil {
			logging.LogWarn(moduleName, fmt.Sprintf("Error notifying configs update: %v", err))
		}
	}
	logging.LogDebug(moduleName, "Module notification completed")
}

func deprovisionResultMessage(preserveLocal, requestSuccessful, clearCredentials bool) string {
	switch {
	case requestSuccessful && preserveLocal:
		return "Success - deprovisioned from controller and preserved local microservices"
	case requestSuccessful:
		return "Success - deprovisioned from controller and cleaned up locally"
	case !clearCredentials && preserveLocal:
		return "Success - preserved local microservices (controller deprovision failed)"
	case !clearCredentials:
		return "Success - cleaned up locally (controller deprovision failed)"
	case preserveLocal:
		return "Success - deprovisioned while preserving local microservices"
	default:
		return "Success - cleaned up locally"
	}
}

// resumeDeprovisionCleanup finishes a deprovision whose cleanup was cut off by a
// daemon stop or crash. It runs in Start, before anything reads the old desired state.
func (fa *FieldAgent) resumeDeprovisionCleanup() {
	pending, err := fa.readPendingDeprovision()
	if err != nil {
		logging.LogWarn(moduleName, fmt.Sprintf("Ignoring an unreadable deprovision record: %v", err))
	}
	if pending == nil || !fa.NotProvisioned() {
		// A provisioned node is never cleaned: the stop came before its credentials were deleted.
		if rmErr := fa.removePendingDeprovision(); rmErr != nil {
			logging.LogWarn(moduleName, fmt.Sprintf("Failed to remove the deprovision record: %v", rmErr))
		}
		return
	}
	if !fa.provisioningMu.TryLock() {
		return
	}
	logging.LogInfo(moduleName, "Resuming the deprovision cleanup that the last daemon stop interrupted")
	fa.deprovisionCleanupActive.Store(true)

	if fa.config.IOFogUUID != "" {
		fa.clearProvisioningConfig()
	}
	// Now, not in the goroutine: the process manager must not start the old workloads.
	fa.clearSQLiteCacheTablesOnDeprovision(pending.PreserveLocal)

	go func() {
		defer fa.endDeprovisionCleanup()
		// Without the engine the old containers would stay, so there is no time limit.
		warnAt, warned := time.Now().Add(resumeEngineWarnAfter), false
		for ; fa.getProcessManager() == nil; time.Sleep(provisioningLockPoll) {
			if fa.isStopping() {
				fa.interruptedDeprovisionCleanup()
				return
			}
			if !warned && time.Now().After(warnAt) {
				warned = true
				logging.LogWarn(moduleName, "The resumed deprovision cleanup waits for the container engine; provisioning is refused until then")
			}
		}
		if fa.runDeprovisionCleanup(*pending) {
			logging.LogInfo(moduleName, "Finished the resumed deprovision cleanup")
		}
	}()
}
