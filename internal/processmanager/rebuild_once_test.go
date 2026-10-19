package processmanager

import (
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/observedgen"
)

type observedStore map[string]int64

func (o observedStore) LoadObservedGenerations() (map[string]int64, error) {
	out := map[string]int64{}
	for k, v := range o {
		out[k] = v
	}
	return out, nil
}

func (o observedStore) SaveObservedGeneration(uuid string, generation int64) error {
	o[uuid] = generation
	return nil
}

func withObserved(t *testing.T, values map[string]int64) {
	t.Helper()
	observedgen.SetStore(observedStore(values))
	t.Cleanup(func() { observedgen.SetStore(nil) })
}

func TestClearDoneRebuild(t *testing.T) {
	withObserved(t, map[string]int64{"ms": 7})
	for _, c := range []struct {
		name    string
		uuid    string
		rebuild int64
		want    bool
	}{
		{"converged at the rebuild's generation", "ms", 7, false},
		{"converged past it", "ms", 6, false},
		{"rebuild not done yet", "ms", 8, true},
		{"no rebuildGeneration (older Controller)", "ms", 0, true},
		{"never converged", "other", 3, true},
	} {
		ms := models.NewMicroservice(c.uuid, "nginx:latest")
		ms.Rebuild = true
		ms.RebuildGeneration = c.rebuild
		clearDoneRebuild(ms)
		if ms.Rebuild != c.want {
			t.Errorf("%s: Rebuild = %v, want %v", c.name, ms.Rebuild, c.want)
		}
	}
}

func TestExecutingNests(t *testing.T) {
	end1 := beginExecuting("ms")
	end2 := beginExecuting("ms")
	end1()
	if !isExecuting("ms") {
		t.Fatal("one of two tasks still executing")
	}
	end2()
	if isExecuting("ms") {
		t.Fatal("no task executing")
	}
}

func rebuildPM(t *testing.T, rebuildGeneration int64) (*ProcessManager, *models.Microservice) {
	pm, _ := newReconcileSchedulePM(t)
	ms := pm.microserviceManager.FindLatestMicroserviceByUUID("ms-a")
	ms.Rebuild = true
	ms.RebuildGeneration = rebuildGeneration
	return pm, ms
}

func updatesFor(pm *ProcessManager, uuid string) int {
	n := 0
	for _, task := range drainTasks(pm.taskQueue) {
		if task.MicroserviceUUID == uuid && task.Action == TaskActionUpdate {
			n++
		}
	}
	return n
}

// node-25, 2026-10-19: the rebuild was done (observed 7) but a list fetched
// while it ran carried Rebuild=true on a new object; the next pass rebuilt again.
func TestReconcileDoesNotRepeatADoneRebuild(t *testing.T) {
	withObserved(t, map[string]int64{"ms-a": 7})
	pm, ms := rebuildPM(t, 7)
	pm.handleLatestMicroservices(&reconcileCycleStats{})
	if n := updatesFor(pm, "ms-a"); n != 0 {
		t.Fatalf("a rebuild already done was queued again (%d UPDATEs)", n)
	}
	if ms.Rebuild {
		t.Fatal("the done rebuild's flag is still set")
	}
}

func TestReconcileStillDoesAPendingRebuild(t *testing.T) {
	withObserved(t, map[string]int64{"ms-a": 6})
	pm, _ := rebuildPM(t, 7)
	pm.handleLatestMicroservices(&reconcileCycleStats{})
	if n := updatesFor(pm, "ms-a"); n != 1 {
		t.Fatalf("a pending rebuild queued %d UPDATEs, want 1", n)
	}
}

func TestReconcileLeavesAnExecutingMicroserviceToItsTask(t *testing.T) {
	withObserved(t, map[string]int64{"ms-a": 6})
	pm, _ := rebuildPM(t, 7)
	end := beginExecuting("ms-a")
	defer end()
	pm.handleLatestMicroservices(&reconcileCycleStats{})
	if n := updatesFor(pm, "ms-a"); n != 0 {
		t.Fatalf("queued %d UPDATEs while a task of ms-a was executing", n)
	}
}

func TestQueuedUpdateForADoneRebuildIsApplied(t *testing.T) {
	withObserved(t, map[string]int64{"ms-a": 7})
	pm, ms := rebuildPM(t, 7)
	if !pm.updateAlreadyApplied(ms) {
		t.Fatal("running, unchanged and its rebuild done: nothing left to do")
	}
	ms.RebuildGeneration = 8
	ms.Rebuild = true
	if pm.updateAlreadyApplied(ms) {
		t.Fatal("a rebuild still due is something to do")
	}
}

// node-25, 2026-10-19, second form: the list the store reloads at start carries
// the rebuild flag a fetch set for a rebuild already done. With its generations
// kept, the pass sees the rebuild was converged past and does not do it again.
func TestReloadedRebuildFlagOfADoneRebuildIsNotDone(t *testing.T) {
	withObserved(t, map[string]int64{"ms-a": 6})
	pm, ms := rebuildPM(t, 5)
	ms.Generation = 6
	pm.handleLatestMicroservices(&reconcileCycleStats{})
	if n := updatesFor(pm, "ms-a"); n != 0 {
		t.Fatalf("a reloaded flag of a done rebuild queued %d UPDATEs", n)
	}
}
