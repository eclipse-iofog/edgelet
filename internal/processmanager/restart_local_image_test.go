package processmanager

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/statusreporter"
)

// After a reboot, a container is there but stopped. The registry is asked only when the
// container alone is not what the Controller wants.
func TestStoppedContainerAsksRegistryOnlyForChange(t *testing.T) {
	const crash = "exitCode=1 oomKilled=false"
	fromLocal, fromRegistry := []string{"remove", "create"}, []string{"pull", "remove", "create"}
	for _, tt := range []struct {
		name string
		// before runs before the pass that queues the task, queued runs after it.
		before func(*models.Microservice, *lifecycleTestEngine)
		queued func(*models.Microservice, *lifecycleTestEngine, *ContainerTask)
		status *models.MicroserviceStatus
		want   []string
	}{
		{name: "nothing changed", want: fromLocal},
		{name: "engine cannot start the container again", want: fromLocal,
			status: exitingStatus("cid", "CRI reason=CONTAINER_EXITED exitCode=0 message=")},
		{name: "unknown state", want: fromLocal,
			status: models.NewMicroserviceStatusWithState(models.MicroserviceStateUnknown)},
		{name: "changed", want: fromRegistry,
			before: func(_ *models.Microservice, e *lifecycleTestEngine) { e.configDrifted = true }},
		{name: "rebuild requested", want: fromRegistry,
			before: func(ms *models.Microservice, _ *lifecycleTestEngine) { ms.Rebuild = true }},
		{name: "changed while the task is queued", want: fromRegistry,
			queued: func(_ *models.Microservice, e *lifecycleTestEngine, _ *ContainerTask) { e.configDrifted = true }},
		{name: "rebuild requested while the task is queued", want: fromRegistry,
			queued: func(ms *models.Microservice, _ *lifecycleTestEngine, _ *ContainerTask) { ms.Rebuild = true }},
		{name: "retry after a failure", want: fromRegistry,
			queued: func(_ *models.Microservice, _ *lifecycleTestEngine, task *ContainerTask) { task.IncrementRetries() }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			clk := withRestartClock(t)
			pm, ms, eng := newPullMissPM(t, "ms-restart")
			eng.configDrifted, eng.missingImage = false, false
			eng.pullErr = errors.New("registry does not answer")
			eng.status = tt.status
			if eng.status == nil {
				eng.status = exitingStatus("cid", crash)
			}
			if tt.before != nil {
				tt.before(ms, eng)
			}

			pm.handleLatestMicroservices(&reconcileCycleStats{})
			clk.Advance(time.Minute) // the wait before a restart
			tasks := drainTasks(pm.taskQueue)
			if len(tasks) == 0 {
				pm.handleLatestMicroservices(&reconcileCycleStats{})
				tasks = drainTasks(pm.taskQueue)
			}
			if len(tasks) != 1 {
				t.Fatalf("tasks=%d", len(tasks))
			}
			if tt.queued != nil {
				tt.queued(ms, eng, tasks[0])
			}
			if err := pm.executeTask(tasks[0]); err != nil {
				t.Fatalf("executeTask: %v", err)
			}
			if !slices.Equal(eng.ops, tt.want) {
				t.Fatalf("operations %v, want %v", eng.ops, tt.want)
			}
		})
	}
}

// A container that crashes between two passes is never seen running. The registry can have a
// repaired image, so only the first restart uses the local one.
func TestCrashLoopAsksRegistry(t *testing.T) {
	clk := withRestartClock(t)
	pm, ms, eng := newPullMissPM(t, "ms-loop")
	eng.configDrifted, eng.missingImage, eng.pullErr = false, false, nil
	restart := func() []string {
		eng.ops, eng.workload, eng.status = nil, labeledWorkload("cid", ms.MicroserviceUUID), exitingStatus("cid", "exitCode=1")
		if err := pm.executeTask(newUpdateTask(ms, eng.workload, eng.status)); err != nil {
			t.Fatal(err)
		}
		clk.Advance(10 * time.Second)
		return eng.ops
	}
	for i, want := range []bool{false, true, true} {
		if ops := restart(); slices.Contains(ops, "pull") != want {
			t.Fatalf("restart %d: operations %v", i+1, ops)
		}
	}
	GetRestartStuckChecker().ResetBackoff(ms.MicroserviceUUID) // it ran for 30 seconds
	if ops := restart(); slices.Contains(ops, "pull") {
		t.Fatalf("restart after a stable run: operations %v", ops)
	}
}

// The Controller sends a rebuild request once. It must not get lost when the next list
// arrives before the queued restart runs.
func TestRebuildRequestDuringQueuedRestartPulls(t *testing.T) {
	withRestartClock(t)
	pm, ms, eng := newPullMissPM(t, "ms-rebuild-once")
	eng.configDrifted, eng.missingImage = false, false
	eng.status = exitingStatus("cid", "exitCode=1")
	task := newUpdateTask(ms, eng.workload, eng.status)
	pm.addTask(task)

	ms.Rebuild = true
	pm.handleLatestMicroservices(&reconcileCycleStats{})
	ms.Rebuild = false
	pm.handleLatestMicroservices(&reconcileCycleStats{})

	if err := pm.executeTask(task); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(eng.ops, "pull") {
		t.Fatalf("operations %v", eng.ops)
	}
}

func TestStoppedContainerWithoutLocalImagePulls(t *testing.T) {
	withRestartClock(t)
	pm, ms, eng := newPullMissPM(t, "ms-no-image")
	eng.configDrifted = false
	eng.status = exitingStatus("cid", "exitCode=1")
	task := newUpdateTask(ms, eng.workload, eng.status)
	if err := pm.executeTask(task); !isImagePullMiss(err) {
		t.Fatalf("got %v, want a missing image", err)
	}
	if !slices.Equal(eng.ops, []string{"pull"}) {
		t.Fatalf("operations %v", eng.ops)
	}
}

// An image of the same name from Docker Hub must not keep the image of the registry away.
func TestRestartFromLocalImageNeedsImageOfRegistry(t *testing.T) {
	for _, tt := range []struct {
		registry, listed string
		pull             bool
	}{
		{"registry.local:5000", "registry.local:5000/org/app:1", false},
		{"registry.local:5000", "docker.io/org/app:1", true},
		{"docker.io", "docker.io/org/app:1", false},
		{"docker.io", "org/app:1", false},
	} {
		t.Run(tt.registry+" "+tt.listed, func(t *testing.T) {
			openLocalReconcileTestDB(t)
			t.Cleanup(func() { statusreporter.GetInstance().ResetProcessManagerStatus() })
			eng := &listedImageEngine{listed: tt.listed}
			cm := NewContainerManager(eng, &lifecycleTestMSM{registry: &models.Registry{URL: tt.registry}}, "edgelet")
			ms := models.NewMicroservice("ms-image", "org/app:1")
			ms.RegistryID = 1
			if err := cm.RestartContainerFromLocalImage(context.Background(), ms, false); err != nil {
				t.Fatal(err)
			}
			if eng.pullCalled != tt.pull || eng.created != tt.listed {
				t.Fatalf("pull %v, created from %q", eng.pullCalled, eng.created)
			}
		})
	}
}
