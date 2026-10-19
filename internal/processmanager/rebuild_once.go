package processmanager

import (
	"sync"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/observedgen"
)

// One rebuild, once. A rebuild whose response was lost is done
// because the microservice's rebuildGeneration is above the generation the node
// converged at; the fetch that sees it sets Rebuild on the object it parsed.
// Container creation clears the flag only on the object its task ran with, so a
// list fetched again while that task ran -- a new object, the flag set again,
// the in-flight flag not carried over -- kept asking for the rebuild already
// done: one lost rebuild became three UPDATEs and an ADD on node-25 (cluster
// conformance, 2026-10-19). The rebuild is due while its generation is above the
// observed one, whatever object carries the flag, and a microservice whose task
// is executing is left to that task.

var executing struct {
	sync.Mutex
	uuids map[string]int
}

// beginExecuting marks a task of uuid as executing; the returned func ends it.
func beginExecuting(uuid string) func() {
	executing.Lock()
	if executing.uuids == nil {
		executing.uuids = map[string]int{}
	}
	executing.uuids[uuid]++
	executing.Unlock()
	return func() {
		executing.Lock()
		if executing.uuids[uuid] <= 1 {
			delete(executing.uuids, uuid)
		} else {
			executing.uuids[uuid]--
		}
		executing.Unlock()
	}
}

func isExecuting(uuid string) bool {
	executing.Lock()
	defer executing.Unlock()
	return executing.uuids[uuid] > 0
}

// clearDoneRebuild drops a rebuild the node already converged past: its
// rebuildGeneration is at or below the generation observed. A Controller that
// sends no rebuildGeneration leaves the flag as it is.
func clearDoneRebuild(ms *models.Microservice) {
	if ms == nil || !ms.Rebuild || ms.RebuildGeneration <= 0 {
		return
	}
	if seen, ok := observedgen.Get(ms.MicroserviceUUID); ok && seen >= ms.RebuildGeneration {
		ms.Rebuild = false
	}
}

// updateAlreadyApplied answers, as a queued UPDATE is about to run, whether
// there is still anything to do: shouldContainerBeUpdated's three reasons --
// a rebuild due, a container not running, a spec drifted -- asked again now.
// An UPDATE queued for a rebuild another task has since done recreated the
// container once more.
func (pm *ProcessManager) updateAlreadyApplied(ms *models.Microservice) bool {
	clearDoneRebuild(ms)
	if ms == nil || ms.Rebuild || pm.containerManager == nil {
		return false
	}
	container, err := pm.containerManager.GetContainerForMicroservice(ms.MicroserviceUUID)
	if err != nil || container == nil {
		return false
	}
	status, err := pm.getLocalContainerStatus(container.ID, ms.MicroserviceUUID)
	if err != nil || status == nil || status.Status != models.MicroserviceStateRunning {
		return false
	}
	return !pm.specDriftedFromContainer(ms, container)
}
