package processmanager

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/statusreporter"
	"github.com/eclipse-iofog/edgelet/internal/store"
	"github.com/eclipse-iofog/edgelet/internal/workloadmeta"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
)

// overlap records when jobs run, so a test can see which ones ran together.
type overlap struct {
	mu      sync.Mutex
	running int
	most    int
	ended   []string
}

func (o *overlap) run(name string, d time.Duration) {
	o.mu.Lock()
	o.running++
	o.most = max(o.most, o.running)
	o.mu.Unlock()
	time.Sleep(d)
	o.mu.Lock()
	o.running--
	o.ended = append(o.ended, name)
	o.mu.Unlock()
}

func TestReconcileStartsLocalWorkloadsInParallel(t *testing.T) {
	pm, _ := newReconcileSchedulePM(t)
	for i := range 10 {
		if err := store.GetInstance().UpsertLocalWorkload(&models.LocalDeployedMicroservice{
			LocalUUID:        fmt.Sprintf("local-p%d", i),
			ApplicationName:  "edgelet",
			MicroserviceName: fmt.Sprintf("p%d", i),
			ManifestYAML:     minimalLocalManifestYAML(),
			ImageName:        "busybox:latest",
			DesiredState:     "running",
			Generation:       1,
		}); err != nil {
			t.Fatal(err)
		}
	}
	var o overlap
	pm.launchLocalDeploymentFn = func(item *models.LocalDeployedMicroservice, _ int64) {
		o.run(item.LocalUUID, 30*time.Millisecond)
	}
	pm.requestFullSweep()
	pm.reconcileScheduled(&reconcileCycleStats{})

	if len(o.ended) != 11 {
		t.Fatalf("pass ended after %d of 11 workloads", len(o.ended))
	}
	if o.most < 2 || o.most > reconcileWorkers {
		t.Fatalf("%d workloads ran at the same time, want 2 to %d", o.most, reconcileWorkers)
	}
}

func TestReconcilePanicDoesNotStopOtherWorkloads(t *testing.T) {
	var o overlap
	forEachParallel([]string{"a", "b", "c"}, 2, func(name string) {
		if name == "a" {
			panic("broken workload")
		}
		o.run(name, 0)
	})
	if len(o.ended) != 2 {
		t.Fatalf("ended: %v", o.ended)
	}
}

func TestDispatchTasksRunsStartsInParallelAndTheRestAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		msm := &listMicroserviceManager{}
		for name, schedule := range map[string]int{"router": 1, "a": 50, "b": 50, "c": 50, "d": 50, "changed": 50} {
			ms := models.NewMicroservice(name, "nginx:latest")
			ms.Schedule = schedule
			msm.items = append(msm.items, ms)
		}
		ctx, cancel := context.WithCancel(context.Background())
		pm := &ProcessManager{ctx: ctx, microserviceManager: msm, taskQueue: NewTaskQueue(10)}
		for _, task := range []*ContainerTask{
			NewContainerTask(TaskActionAdd, "router"),
			NewContainerTask(TaskActionAdd, "a"),
			NewContainerTask(TaskActionAdd, "b"),
			NewContainerTask(TaskActionRemove, "old"),
			NewContainerTask(TaskActionAdd, "c"),
			{Action: TaskActionUpdate, MicroserviceUUID: "d", restart: true},
			NewContainerTask(TaskActionUpdate, "changed"),
		} {
			if !pm.taskQueue.Add(task) {
				t.Fatal("task not queued")
			}
		}
		var o overlap
		start := time.Now()
		ends := map[string]time.Duration{}
		done := make(chan struct{})
		go func() {
			defer close(done)
			pm.dispatchTasks(func(task *ContainerTask) {
				o.run(task.MicroserviceUUID, time.Second)
				o.mu.Lock()
				ends[task.MicroserviceUUID] = time.Since(start)
				o.mu.Unlock()
			})
		}()
		time.Sleep(10 * time.Second)
		cancel()
		<-done
		want := map[string]time.Duration{
			"router": 1 * time.Second, // earlier schedule, alone
			"a":      2 * time.Second, "b": 2 * time.Second,
			"old": 3 * time.Second,
			"c":   4 * time.Second, "d": 4 * time.Second, // d only starts again after a stop
			"changed": 5 * time.Second,
		}
		for name, at := range want {
			if ends[name] != at {
				t.Errorf("%s ended after %s, want %s", name, ends[name], at)
			}
		}
		if o.most != 2 || slices.Index(o.ended, "router") != 0 {
			t.Errorf("most at the same time %d, order %v", o.most, o.ended)
		}
	})
}

func TestUnsettledWorkloadIsRetriedBetweenFullSweeps(t *testing.T) {
	pm, trace := newReconcileSchedulePM(t)
	now := time.Now()
	pm.reconcileNow = func() time.Time { return now }
	for _, uuid := range []string{"ms-a", "ms-b"} {
		statusreporter.GetInstance().UpdateProcessManagerStatus(func(s *models.ProcessManagerStatus) {
			s.SetMicroservicesState(uuid, models.MicroserviceStateRunning)
		})
	}
	setLocal := func(state string) {
		item := loadLocalWorkload("local-1")
		item.RuntimeState, item.State, item.ObservedGeneration = state, state, item.Generation
		if err := store.GetInstance().UpsertLocalWorkload(item); err != nil {
			t.Fatal(err)
		}
	}
	eng := recordingEngineOf(t, pm)
	eng.byUUID["cp-1"] = labeledWorkload("cid-cp", "cp-1")

	setLocal("failed")
	pm.reconcileScheduled(&reconcileCycleStats{}) // the first tick starts both intervals
	now = now.Add(unsettledReconcileInterval)
	if idle := pm.reconcileScheduled(&reconcileCycleStats{}); idle {
		t.Fatal("a failed workload was not reconciled after the interval")
	}
	if got := trace.snapshot(); !slices.Contains(got, "local:local-1") {
		t.Fatalf("failed workload not started again: %v", got)
	}
	eng.mu.Lock()
	checked := len(eng.specFor)
	eng.mu.Unlock()
	if checked != 0 {
		t.Fatal("running workloads were compared between two sweeps")
	}

	setLocal("running")
	now = now.Add(unsettledReconcileInterval)
	if idle := pm.reconcileScheduled(&reconcileCycleStats{}); !idle {
		t.Fatal("a node where everything runs was checked between two sweeps")
	}
}

func TestUnchangedCheckIsNotWritten(t *testing.T) {
	newReconcileSchedulePM(t)
	item := loadLocalWorkload("local-1")
	before := item.LastReconcileAt
	item.LastReconcileAt += 100
	item.LastTransitionAt += 100
	if err := persistLocalWorkloadIfPresent(item); err != nil {
		t.Fatal(err)
	}
	if got := loadLocalWorkload("local-1").LastReconcileAt; got != before {
		t.Fatal("a check without a change was written")
	}
	item.RuntimeState = "exiting"
	if err := persistLocalWorkloadIfPresent(item); err != nil {
		t.Fatal(err)
	}
	if got := loadLocalWorkload("local-1"); got.RuntimeState != "exiting" || got.LastReconcileAt == before {
		t.Fatalf("a change was not written: %+v", got)
	}
}

func TestReconcileStopsLocalWorkloadsBeforeItStartsOthers(t *testing.T) {
	pm, trace := newReconcileSchedulePM(t)
	for i, desired := range []string{"running", "running", "stopped", "deleted"} {
		if err := store.GetInstance().UpsertLocalWorkload(&models.LocalDeployedMicroservice{
			LocalUUID:        fmt.Sprintf("local-%s-%d", desired, i),
			ApplicationName:  "edgelet",
			MicroserviceName: fmt.Sprintf("m%d", i),
			ManifestYAML:     minimalLocalManifestYAML(),
			ImageName:        "busybox:latest",
			DesiredState:     desired,
			Generation:       1,
		}); err != nil {
			t.Fatal(err)
		}
	}
	pm.requestFullSweep()
	pm.reconcileScheduled(&reconcileCycleStats{})
	got := trace.snapshot()
	firstStart := slices.IndexFunc(got, func(s string) bool { return strings.HasPrefix(s, "local:") })
	for _, uuid := range []string{"local-stopped-2", "local-deleted-3"} {
		if at := slices.Index(got, "container:"+uuid); at < 0 || at > firstStart {
			t.Errorf("%s was not handled before the first start: %v", uuid, got)
		}
	}
}

func TestFullSweepIntervalWithoutEvents(t *testing.T) {
	for name, want := range map[string]time.Duration{
		"edgelet": 5 * time.Minute,
		"docker":  time.Minute,
		"podman":  time.Minute,
	} {
		now := time.Now()
		pm := &ProcessManager{engineName: name, reconcileNow: func() time.Time { return now }}
		pm.consumeFullSweepDue()
		now = now.Add(want - time.Second)
		if pm.consumeFullSweepDue() {
			t.Errorf("%s: full sweep before %s", name, want)
		}
		now = now.Add(time.Second)
		if !pm.consumeFullSweepDue() {
			t.Errorf("%s: no full sweep after %s", name, want)
		}
	}
}

// A microservice that runs again must lose its restart delay between two sweeps.
// Otherwise crashes that are minutes apart make the delay grow to 5 minutes.
func TestRestartDelayEndsBetweenFullSweeps(t *testing.T) {
	pm, _ := newReconcileSchedulePM(t)
	clk := withRestartClock(t)
	resetStatusSyncStateForTest(clk.Now)
	t.Cleanup(func() { resetStatusSyncStateForTest(nil) })
	pm.reconcileNow = clk.Now
	checker := GetRestartStuckChecker()
	pm.reconcileScheduled(&reconcileCycleStats{}) // starts both intervals

	checker.RecordIfNew("ms-a")
	pm.refreshStartedWorkload("ms-a")
	if checker.ConsecutiveFailures("ms-a") != 1 {
		t.Fatal("failure not recorded")
	}
	clk.Advance(unsettledReconcileInterval)
	pm.reconcileScheduled(&reconcileCycleStats{})
	if n := checker.ConsecutiveFailures("ms-a"); n != 0 {
		t.Fatalf("%d failures still count after a minute of running", n)
	}
}

func TestRunningCountFollowsContainerEvents(t *testing.T) {
	pm, _ := newReconcileSchedulePM(t)
	eng := recordingEngineOf(t, pm)
	pm.reconcileScheduled(&reconcileCycleStats{})
	if pm.takeRuntimeChanged() {
		t.Fatal("a pass without an event asks for a new count")
	}
	eng.mu.Lock()
	eng.byUUID["ms-a"].State = engine.ContainerStateRunning
	eng.mu.Unlock()
	pm.ReconcileRuntimeEvent("ms-a", runtimeEventStart)
	if !pm.takeRuntimeChanged() {
		t.Fatal("the start of a container does not lead to a new count")
	}
	if pm.takeRuntimeChanged() {
		t.Fatal("one event leads to more than one count")
	}
}

type listingEngine struct {
	*recordingEngine
	running map[string]struct{}
}

func (e *listingEngine) RunningMicroserviceUUIDs() (map[string]struct{}, error) {
	return e.running, nil
}

// An event can be lost, for example while the event stream starts again.
func TestStoppedContainerWithoutEventIsFoundBetweenFullSweeps(t *testing.T) {
	pm, trace := newReconcileSchedulePM(t)
	rec := recordingEngineOf(t, pm)
	rec.byUUID["cp-1"] = labeledWorkload("cid-cp", "cp-1")
	eng := &listingEngine{recordingEngine: rec, running: map[string]struct{}{"ms-a": {}, "ms-b": {}, "local-1": {}}}
	pm.engine = eng
	now := time.Now()
	pm.reconcileNow = func() time.Time { return now }
	for _, uuid := range []string{"ms-a", "ms-b"} {
		statusreporter.GetInstance().UpdateProcessManagerStatus(func(s *models.ProcessManagerStatus) {
			s.SetMicroservicesState(uuid, models.MicroserviceStateRunning)
		})
	}
	item := loadLocalWorkload("local-1")
	item.RuntimeState, item.State, item.ObservedGeneration = "running", "running", item.Generation
	if err := store.GetInstance().UpsertLocalWorkload(item); err != nil {
		t.Fatal(err)
	}
	pm.reconcileScheduled(&reconcileCycleStats{}) // starts both intervals

	now = now.Add(unsettledReconcileInterval)
	if idle := pm.reconcileScheduled(&reconcileCycleStats{}); !idle {
		t.Fatal("reconciled although every container runs")
	}
	delete(eng.running, "ms-a")
	delete(eng.running, "local-1")
	now = now.Add(unsettledReconcileInterval)
	pm.reconcileScheduled(&reconcileCycleStats{})
	got := trace.snapshot()
	if !slices.Contains(got, "container:ms-a") || !slices.Contains(got, "container:local-1") {
		t.Fatalf("stopped containers were not found: %v", got)
	}
	if slices.Contains(got, "container:ms-b") {
		t.Fatalf("a running container was inspected: %v", got)
	}
}

type listStateManager struct {
	MicroserviceManagerInterface
	known bool
}

func (m *listStateManager) MicroserviceListKnown() bool { return m.known }

type oneContainerEngine struct {
	*recordingEngine
	removed []string
}

func (e *oneContainerEngine) GetAllContainers() ([]engine.Container, error) {
	return []engine.Container{*labeledWorkload("cid-old", "ms-old")}, nil
}

func (e *oneContainerEngine) RemoveContainer(id string, _ bool) error {
	e.removed = append(e.removed, id)
	return nil
}

// Without the list, every container of the Controller looks like one that was deleted.
func TestCleanupWaitsForMicroserviceList(t *testing.T) {
	pm, _ := newReconcileSchedulePM(t)
	eng := &oneContainerEngine{recordingEngine: recordingEngineOf(t, pm)}
	eng.byUUID["ms-old"] = labeledWorkload("cid-old", "ms-old")
	list := &listStateManager{MicroserviceManagerInterface: pm.microserviceManager}
	pm.engine, pm.containerManager.engine, pm.microserviceManager = eng, eng, list

	if _, err := pm.deleteRemainingMicroservices(); err != nil {
		t.Fatal(err)
	}
	if len(eng.removed) != 0 {
		t.Fatalf("removed %v before the list was loaded", eng.removed)
	}
	list.known = true
	if _, err := pm.deleteRemainingMicroservices(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(eng.removed, []string{"cid-old"}) {
		t.Fatalf("removed %v, want the container of the deleted microservice", eng.removed)
	}
}

type labelledEngine struct {
	*recordingEngine
	containers []engine.Container
	removed    []string
}

func (e *labelledEngine) GetAllContainers() ([]engine.Container, error) { return e.containers, nil }

func (e *labelledEngine) GetContainer(uuid string) (*engine.Container, error) {
	for i := range e.containers {
		if workloadmeta.MicroserviceUIDFromLabels(e.containers[i].Labels) == uuid {
			return &e.containers[i], nil
		}
	}
	return nil, nil
}

func (e *labelledEngine) RemoveContainer(id string, _ bool) error {
	e.removed = append(e.removed, id)
	return nil
}

// The Controller doesn't list the microservices of `edgelet deploy`, whatever their
// network mode is. The cleanup and a deprovision that keeps local ones leave them alone.
func TestLocalHostNetworkMicroserviceIsKept(t *testing.T) {
	workload := func(id, application string, hostNetwork bool) engine.Container {
		return engine.Container{ID: id, State: engine.ContainerStateRunning, Labels: workloadmeta.BuildLabels(workloadmeta.BuildInput{
			MicroserviceUUID: "ms-" + id,
			ApplicationName:  application,
			NodeUUID:         "node-1",
			HostNetwork:      hostNetwork,
		})}
	}
	steps := map[string]func(pm *ProcessManager) error{
		"cleanup": func(pm *ProcessManager) error {
			_, err := pm.deleteRemainingMicroservices()
			return err
		},
		"deprovision keeps local": func(pm *ProcessManager) error {
			return pm.StopRunningMicroservicesWithScope("node-1", true, false)
		},
	}
	for name, step := range steps {
		t.Run(name, func(t *testing.T) {
			pm, _ := newReconcileSchedulePM(t)
			eng := &labelledEngine{recordingEngine: recordingEngineOf(t, pm), containers: []engine.Container{
				workload("local-bridge", workloadmeta.LocalDeployApplicationName, false),
				workload("local-host", workloadmeta.LocalDeployApplicationName, true),
				workload("managed-bridge", "app", false),
				workload("managed-host", "app", true),
			}}
			list := &listStateManager{MicroserviceManagerInterface: pm.microserviceManager, known: true}
			pm.engine, pm.containerManager.engine, pm.microserviceManager = eng, eng, list

			if err := step(pm); err != nil {
				t.Fatal(err)
			}
			if want := []string{"managed-bridge", "managed-host"}; !slices.Equal(eng.removed, want) {
				t.Fatalf("removed %v, want %v", eng.removed, want)
			}
		})
	}
}

func TestFailedCleanupIsTriedAgainBetweenFullSweeps(t *testing.T) {
	pm, _ := newReconcileSchedulePM(t)
	now := time.Now()
	pm.reconcileNow = func() time.Time { return now }
	pm.reconcileScheduled(&reconcileCycleStats{}) // starts the interval
	pm.noteCleanupFailed()
	pm.reconcileScheduled(&reconcileCycleStats{})
	if pm.takeRuntimeChanged() {
		t.Fatal("the cleanup is repeated at every tick")
	}
	for i, want := range []bool{true, false} {
		now = now.Add(unsettledReconcileInterval)
		pm.reconcileScheduled(&reconcileCycleStats{})
		if got := pm.takeRuntimeChanged(); got != want {
			t.Fatalf("minute %d: cleanup due %v, want %v", i+1, got, want)
		}
	}
}
