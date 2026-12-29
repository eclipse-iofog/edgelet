package processmanager

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/statusreporter"
	"github.com/eclipse-iofog/edgelet/internal/store"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
)

const sandboxTestStep = 100 * time.Millisecond

// sandboxEngine behaves like the embedded engine: a create removes every pod sandbox of
// the microservice, and the start of a container without its sandbox fails.
type sandboxEngine struct {
	engine.ContainerEngine
	mu       sync.Mutex
	uuid     string
	id       string
	state    models.MicroserviceState
	created  int
	pull     time.Duration
	pulls    int
	failNext error
	onExit   func()
	busy     int // creates and starts that run now
	most     int
}

func (e *sandboxEngine) step(d time.Duration) (done func()) {
	e.mu.Lock()
	e.busy++
	e.most = max(e.most, e.busy)
	e.mu.Unlock()
	time.Sleep(d)
	return func() {
		e.mu.Lock()
		e.busy--
		e.mu.Unlock()
	}
}

func (e *sandboxEngine) current() (id string, state models.MicroserviceState, created int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.id, e.state, e.created
}

func (e *sandboxEngine) GetContainer(string) (*engine.Container, error) {
	id, _, _ := e.current()
	return e.GetContainerByID(id)
}

func (e *sandboxEngine) GetContainerByID(id string) (*engine.Container, error) {
	if current, _, _ := e.current(); id == "" || id != current {
		return nil, nil
	}
	return labeledWorkload(id, e.uuid), nil
}

func (e *sandboxEngine) GetContainerStatus(id, _ string) (*models.MicroserviceStatus, error) {
	current, state, _ := e.current()
	if id != current {
		return nil, errors.New("container not found")
	}
	if state == models.MicroserviceStateExiting {
		return exitingStatus(id, "CRI reason=CONTAINER_EXITED exitCode=143"), nil
	}
	status := models.NewMicroserviceStatusWithState(state)
	status.ContainerID = id
	return status, nil
}

func (e *sandboxEngine) StopContainer(string) error {
	e.mu.Lock()
	ran := e.state == models.MicroserviceStateRunning
	e.state = models.MicroserviceStateExiting
	e.mu.Unlock()
	if ran && e.onExit != nil {
		e.onExit()
	}
	time.Sleep(sandboxTestStep)
	return nil
}

func (e *sandboxEngine) RemoveContainer(id string, _ bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.id == id {
		e.id = ""
	}
	return nil
}

func (e *sandboxEngine) CreateContainer(*models.Microservice, string) (string, error) {
	done := e.step(sandboxTestStep)
	defer done()
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.failNext; err != nil {
		e.failNext = nil
		return "", err
	}
	e.created++
	e.id = fmt.Sprintf("new-%d", e.created)
	e.state = models.MicroserviceStateCreated
	return e.id, nil
}

func (e *sandboxEngine) StartContainer(id string) error {
	done := e.step(sandboxTestStep)
	defer done()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.id != id {
		return errors.New("can't find shim for sandbox")
	}
	e.state = models.MicroserviceStateRunning
	return nil
}

func (e *sandboxEngine) PullImage(string, *models.Registry, *engine.PullImageOptions) error {
	e.mu.Lock()
	e.pulls++
	e.mu.Unlock()
	time.Sleep(e.pull)
	return nil
}

func (*sandboxEngine) FindLocalImage(string, string, bool) (bool, error)      { return true, nil }
func (*sandboxEngine) GetContainerIPAddress(string) (string, error)           { return "", nil }
func (*sandboxEngine) GetContainerSandboxID(string) (string, error)           { return "", nil }
func (*sandboxEngine) GetAllContainers() ([]engine.Container, error)          { return nil, nil }
func (*sandboxEngine) RunningMicroserviceUUIDs() (map[string]struct{}, error) { return nil, nil }
func (*sandboxEngine) AreMicroserviceAndContainerEqual(string, *models.Microservice, *models.Registry) bool {
	return true
}

type registryListManager struct{ listMicroserviceManager }

func (*registryListManager) GetRegistry(int) *models.Registry {
	return models.NewRegistry(1, "docker.io", true, "", "", "")
}

// newReplacementPM returns a process manager with one running microservice, "ms-1" in
// container "old".
func newReplacementPM(t *testing.T, fromController bool) (*ProcessManager, *sandboxEngine, *models.Microservice) {
	t.Helper()
	openLocalReconcileTestDB(t)
	resetRestartStuckCheckerForTest(nil)
	t.Cleanup(func() {
		statusreporter.GetInstance().ResetProcessManagerStatus()
		resetRestartStuckCheckerForTest(nil)
	})
	msm := &registryListManager{}
	var ms *models.Microservice
	if fromController {
		ms = models.NewMicroservice("ms-1", "nginx:latest")
		ms.RegistryID = 1
		msm.items = append(msm.items, ms)
	} else if err := store.GetInstance().UpsertLocalWorkload(&models.LocalDeployedMicroservice{
		LocalUUID: "ms-1", ManifestYAML: minimalLocalManifestYAML(), ContainerID: "old",
		DesiredState: "running", RuntimeState: "running", Generation: 1, ObservedGeneration: 1,
	}); err != nil {
		t.Fatal(err)
	}
	eng := &sandboxEngine{uuid: "ms-1", id: "old", state: models.MicroserviceStateRunning}
	ctx, cancel := context.WithCancel(context.Background())
	pm := &ProcessManager{
		engineName: "edgelet", ctx: ctx, cancel: cancel, engine: eng,
		logger:              logging.NewModuleLogger(ProcessManagerModuleName),
		microserviceManager: msm,
		containerManager:    NewContainerManager(eng, msm, "edgelet"),
		taskQueue:           NewTaskQueue(10),
		updateChan:          make(chan struct{}, 1),
	}
	t.Cleanup(cancel)
	eng.onExit = func() { pm.ReconcileRuntimeEvent("ms-1", runtimeEventExit) }
	return pm, eng, ms
}

// runDaemon runs the task queue and a monitor for container events and marked
// microservices until the returned function is called. The channels belong to the
// synctest bubble of the caller.
func runDaemon(pm *ProcessManager) (stop func()) {
	pm.ctx, pm.cancel = context.WithCancel(context.Background())
	pm.taskQueue = NewTaskQueue(10)
	pm.updateChan = make(chan struct{}, 1)
	pm.runtimeEvents = make(chan runtimeEventSignal, 10)
	pm.setReconcileMonitorRunning(true)
	var wg sync.WaitGroup
	wg.Go(func() { pm.dispatchTasks(pm.runTaskRecovered) })
	wg.Go(func() {
		for {
			select {
			case <-pm.ctx.Done():
				return
			case ev := <-pm.runtimeEvents:
				pm.deliverRuntimeEvent(ev)
			case <-pm.updateChan:
				for uuid := range pm.takeReconcileDirty() {
					pm.reconcileWorkload(uuid, nil)
				}
			}
		}
	})
	return func() {
		pm.cancel()
		wg.Wait()
	}
}

func holdReplacement(t *testing.T, pm *ProcessManager) (unlock func()) {
	t.Helper()
	unlock, err := pm.LockReplacement("ms-1")
	if err != nil {
		t.Fatal(err)
	}
	return unlock
}

// waitForCommand returns when a command waits for the lock.
func waitForCommand(t *testing.T, pm *ProcessManager) {
	t.Helper()
	for range 500 {
		pm.replacements.mu.Lock()
		waiting := len(pm.replacements.held["ms-1"].waiting)
		pm.replacements.mu.Unlock()
		if waiting == 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the command does not wait")
}

// The exit of the old container reaches the reconcile while the command replaces it. The
// second replacement removed the sandbox of the first one, and the command failed.
func TestRestartReplacesContainerOnce(t *testing.T) {
	for name, fromController := range map[string]bool{"local": false, "controller": true} {
		t.Run(name, func(t *testing.T) {
			pm, eng, _ := newReplacementPM(t, fromController)
			synctest.Test(t, func(t *testing.T) {
				stop := runDaemon(pm)
				if err := pm.RestartMicroservice("ms-1"); err != nil {
					t.Errorf("restart: %v", err)
				}
				time.Sleep(time.Minute)
				stop()
				if id, state, created := eng.current(); created != 1 || id != "new-1" || state != models.MicroserviceStateRunning || eng.most != 1 {
					t.Fatalf("container %q is %s after %d creates, %d at the same time", id, state, created, eng.most)
				}
			})
		})
	}
}

// Every combination ends with one running container and without an error.
func TestCommandsAndReconcileTakeTurns(t *testing.T) {
	for name, fromController := range map[string]bool{"local": false, "controller": true} {
		t.Run(name, func(t *testing.T) {
			for offset := time.Duration(0); offset <= 6*sandboxTestStep; offset += sandboxTestStep / 2 {
				pm, eng, _ := newReplacementPM(t, fromController)
				synctest.Test(t, func(t *testing.T) {
					stop := runDaemon(pm)
					var commands sync.WaitGroup
					// The container ends by itself, then two commands arrive.
					commands.Go(func() { _ = eng.StopContainer("old") })
					commands.Go(func() {
						time.Sleep(offset)
						if err := pm.RestartMicroservice("ms-1"); err != nil {
							t.Errorf("offset %s: restart: %v", offset, err)
						}
					})
					commands.Go(func() {
						time.Sleep(offset / 2)
						if err := pm.StartMicroservice("ms-1"); err != nil {
							t.Errorf("offset %s: start: %v", offset, err)
						}
					})
					commands.Wait()
					time.Sleep(time.Minute)
					stop()
					if _, state, _ := eng.current(); state != models.MicroserviceStateRunning || eng.most != 1 {
						t.Fatalf("offset %s: container is %s, %d replacements at the same time", offset, state, eng.most)
					}
				})
			}
		})
	}
}

// A restart that waited for a replacement has what it wants: a new container.
func TestRestartDuringReplacementDoesNotRepeatIt(t *testing.T) {
	pm, eng, ms := newReplacementPM(t, true)
	eng.pull = time.Second
	synctest.Test(t, func(t *testing.T) {
		stop := runDaemon(pm)
		ms.Rebuild = true
		pm.markReconcile("ms-1")
		time.Sleep(sandboxTestStep)
		if err := pm.RestartMicroservice("ms-1"); err != nil {
			t.Error(err)
		}
		time.Sleep(time.Minute)
		stop()
		if _, state, created := eng.current(); created != 1 || state != models.MicroserviceStateRunning {
			t.Fatalf("container is %s after %d creates", state, created)
		}
	})
}

// When a command fails, the reconcile that it kept away starts the microservice.
func TestReconcileRepairsFailedRestart(t *testing.T) {
	for name, fromController := range map[string]bool{"local": false, "controller": true} {
		t.Run(name, func(t *testing.T) {
			pm, eng, _ := newReplacementPM(t, fromController)
			eng.failNext = errors.New("no space left on device")
			synctest.Test(t, func(t *testing.T) {
				stop := runDaemon(pm)
				if err := pm.RestartMicroservice("ms-1"); err == nil {
					t.Error("restart reported success")
				}
				time.Sleep(time.Minute)
				stop()
				if _, state, created := eng.current(); created != 1 || state != models.MicroserviceStateRunning {
					t.Fatalf("container is %s after %d creates", state, created)
				}
			})
		})
	}
}

// A task that finds the lock held runs after the command, and only if it is still needed.
func TestTaskWaitsForCommand(t *testing.T) {
	for _, tt := range []struct {
		name    string
		plan    func(ms *models.Microservice) *ContainerTask
		created int
		gone    bool
	}{
		{name: "restart", plan: func(ms *models.Microservice) *ContainerTask {
			return newUpdateTask(ms, labeledWorkload("old", "ms-1"), exitingStatus("old", ""))
		}},
		{name: "changed settings", plan: func(ms *models.Microservice) *ContainerTask {
			return newUpdateTask(ms, labeledWorkload("old", "ms-1"), newRunningStatus("old"))
		}},
		{name: "rebuild", created: 1, plan: func(ms *models.Microservice) *ContainerTask {
			ms.Rebuild = true
			defer func() { ms.Rebuild = false }() // the create of the command clears it
			return newUpdateTask(ms, labeledWorkload("old", "ms-1"), newRunningStatus("old"))
		}},
		{name: "add", plan: func(*models.Microservice) *ContainerTask { return NewContainerTask(TaskActionAdd, "ms-1") }},
		{name: "remove", gone: true, plan: func(*models.Microservice) *ContainerTask { return NewContainerTask(TaskActionRemove, "ms-1") }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pm, eng, ms := newReplacementPM(t, true)
			unlock := holdReplacement(t, pm)
			if !pm.addTask(tt.plan(ms)) {
				t.Fatal("task not queued")
			}
			task, _ := pm.taskQueue.Get(pm.ctx)
			pm.runTask(task)
			if id, _, _ := eng.current(); id != "old" || pm.taskQueue.Size() != 0 {
				t.Fatalf("the task ran while a command held the lock: container %q", id)
			}
			if task.createsContainer() && pm.addTask(NewContainerTask(TaskActionUpdate, "ms-1")) {
				t.Fatal("a second task was queued while the first one waits")
			}
			eng.mu.Lock()
			eng.id, eng.state = "restarted", models.MicroserviceStateRunning
			eng.mu.Unlock()
			unlock()

			task, _ = pm.taskQueue.Get(pm.ctx)
			pm.runTask(task)
			id, _, created := eng.current()
			if created != tt.created || (id == "") != tt.gone {
				t.Fatalf("container %q after %d creates, want %d", id, created, tt.created)
			}
			if pm.replacements.skipHeld("ms-1") {
				t.Fatal("the lock is still held")
			}
		})
	}
}

func TestReconcileSkipsMicroserviceDuringCommand(t *testing.T) {
	pm, eng, ms := newReplacementPM(t, true)
	eng.state = models.MicroserviceStateExiting
	unlock := holdReplacement(t, pm)
	for _, ms.Delete = range []bool{false, true} {
		pm.reconcileWorkload("ms-1", nil)
		if pm.taskQueue.Size() != 0 || pm.ReconcilePending("ms-1") {
			t.Fatal("reconcile acted during a command")
		}
	}
	unlock()
	if !pm.ReconcilePending("ms-1") {
		t.Fatal("reconcile was not caught up")
	}
}

func TestWaitingTaskIsDroppedAfterStop(t *testing.T) {
	pm, _, ms := newReplacementPM(t, true)
	unlock := holdReplacement(t, pm)
	pm.addMicroservice(ms)
	task, _ := pm.taskQueue.Get(pm.ctx)
	pm.runTask(task)
	pm.taskQueue.Close()
	unlock()
	if ms.GetIsUpdating() || pm.taskQueue.SkipInFlight("ms-1") {
		t.Fatal("the microservice stays in flight")
	}
}

func TestReplacementLockKeepsOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var locks replacementLocks
		locks.lock("a")
		if locks.lock("b") {
			t.Fatal("another microservice had to wait")
		}
		var order []int
		for i := range 3 {
			go func() {
				waited := locks.lock("a")
				order = append(order, i)
				if !waited {
					t.Error("did not wait")
				}
				locks.unlock("a")
			}()
			synctest.Wait()
		}
		if _, reconcile := locks.unlock("a"); reconcile {
			t.Error("reconcile without a skipped pass")
		}
		synctest.Wait()
		if !slices.Equal(order, []int{0, 1, 2}) || len(locks.held) != 1 {
			t.Fatalf("order %v, %d locks held", order, len(locks.held))
		}
	})
}

func TestWaitingCommandEndsWhenEdgeletStops(t *testing.T) {
	for name, command := range map[string]func(*ProcessManager) error{
		"restart": func(pm *ProcessManager) error { return pm.RestartMicroservice("ms-1") },
		"start":   func(pm *ProcessManager) error { return pm.StartMicroservice("ms-1") },
		"deploy": func(pm *ProcessManager) error {
			_, err := pm.LockReplacement("ms-1")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			pm, eng, _ := newReplacementPM(t, true)
			eng.state = models.MicroserviceStateExiting
			unlock := holdReplacement(t, pm)
			result := make(chan error, 1)
			go func() { result <- command(pm) }()
			waitForCommand(t, pm)
			pm.PrepareStop()
			t.Cleanup(func() { SetQuiesced(false) })
			unlock()
			if err := <-result; !errors.Is(err, engine.ErrReconcilePaused) {
				t.Fatalf("got %v", err)
			}
			if id, state, _ := eng.current(); id != "old" || state != models.MicroserviceStateExiting {
				t.Fatalf("container %q is %s", id, state)
			}
			if pm.replacements.skipHeld("ms-1") {
				t.Fatal("the lock is still held")
			}
		})
	}
}

// The Controller deletes the microservice while a command waits.
func TestWaitingCommandDoesNotBringDeletedMicroserviceBack(t *testing.T) {
	for name, command := range map[string]func(*ProcessManager) error{
		"restart": func(pm *ProcessManager) error { return pm.RestartMicroservice("ms-1") },
		"start":   func(pm *ProcessManager) error { return pm.StartMicroservice("ms-1") },
	} {
		t.Run(name, func(t *testing.T) {
			pm, eng, ms := newReplacementPM(t, true)
			unlock := holdReplacement(t, pm)
			result := make(chan error, 1)
			go func() { result <- command(pm) }()
			waitForCommand(t, pm)
			ms.Delete = true
			_ = eng.RemoveContainer("old", false)
			unlock()
			if err := <-result; !errors.Is(err, ErrLocalMicroserviceRemoved) {
				t.Fatalf("got %v", err)
			}
			if _, _, created := eng.current(); created != 0 {
				t.Fatal("the microservice came back")
			}
		})
	}
}

// The Controller asks for a rebuild while a restart stops the container. The restart then
// pulls the image, because its create ends the request.
func TestRebuildRequestDuringRestartPullsImage(t *testing.T) {
	pm, eng, ms := newReplacementPM(t, true)
	synctest.Test(t, func(t *testing.T) {
		stop := runDaemon(pm)
		onExit := eng.onExit
		eng.onExit = func() {
			ms.Rebuild = true
			onExit()
		}
		if err := pm.RestartMicroservice("ms-1"); err != nil {
			t.Error(err)
		}
		time.Sleep(time.Minute)
		stop()
		if _, state, created := eng.current(); eng.pulls == 0 || ms.Rebuild || created != 1 || state != models.MicroserviceStateRunning {
			t.Fatalf("%d pulls, %d creates, rebuild %v, container is %s", eng.pulls, created, ms.Rebuild, state)
		}
	})
}

// A restart that is not repeated still records the new container of a local microservice.
func TestSkippedRestartRecordsContainer(t *testing.T) {
	pm, eng, _ := newReplacementPM(t, false)
	unlock := holdReplacement(t, pm)
	result := make(chan error, 1)
	go func() { result <- pm.RestartMicroservice("ms-1") }()
	waitForCommand(t, pm)
	eng.mu.Lock()
	eng.id = "replaced"
	eng.mu.Unlock()
	unlock()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	item, err := store.GetInstance().GetLocalWorkload("ms-1")
	if err != nil || item.ContainerID != "replaced" {
		t.Fatalf("record %+v, %v", item, err)
	}
	if _, _, created := eng.current(); created != 0 {
		t.Fatal("restarted again")
	}
}
