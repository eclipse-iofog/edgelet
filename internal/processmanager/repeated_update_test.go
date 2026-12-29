package processmanager

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/statusreporter"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
)

// replacedListMSM returns a new microservice object after every list from the Controller.
type replacedListMSM struct {
	mu sync.Mutex
	ms *models.Microservice
}

func (m *replacedListMSM) receive(image string, rebuild bool) {
	ms := models.NewMicroservice("ms-1", image)
	ms.RegistryID = 1
	ms.Rebuild = rebuild
	m.mu.Lock()
	defer m.mu.Unlock()
	ms.KeepRebuildRequest(m.ms) // as the field agent does
	m.ms = ms
}

func (m *replacedListMSM) FindLatestMicroserviceByUUID(string) *models.Microservice {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ms
}

func (m *replacedListMSM) GetLatestMicroservices() []*models.Microservice {
	return []*models.Microservice{m.FindLatestMicroserviceByUUID("")}
}

func (m *replacedListMSM) GetCurrentMicroservices() []*models.Microservice { return nil }
func (m *replacedListMSM) GetRegistry(int) *models.Registry {
	return &models.Registry{ID: 1, URL: "registry.example"}
}
func (m *replacedListMSM) SetCurrentMicroservices([]*models.Microservice) {}

// slowPullEngine runs one container. A pull waits for the test.
type slowPullEngine struct {
	lifecycleTestEngine
	mu      sync.Mutex
	image   string
	created []string
	pulling chan string
	release chan struct{}
}

func (e *slowPullEngine) GetContainer(string) (*engine.Container, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.image == "" {
		return nil, nil
	}
	c := labeledWorkload("cid", "ms-1")
	c.Image = e.image
	return c, nil
}

func (e *slowPullEngine) PullImage(ref string, _ *models.Registry, opts *engine.PullImageOptions) error {
	select {
	case e.pulling <- ref:
	case <-opts.Ctx.Done():
		return opts.Ctx.Err()
	}
	<-e.release
	return nil
}

func (e *slowPullEngine) RemoveContainer(string, bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.image = ""
	return nil
}

func (e *slowPullEngine) CreateContainer(ms *models.Microservice, _ string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.image = ms.ImageName
	e.created = append(e.created, ms.ImageName)
	return "cid", nil
}

func (e *slowPullEngine) StartContainer(string) error { return nil }

func (e *slowPullEngine) AreMicroserviceAndContainerEqual(_ string, ms *models.Microservice, _ *models.Registry) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.image == ms.ImageName
}

// updateInFlight reports whether an ADD or UPDATE task is queued or running.
func updateInFlight(q *TaskQueue) bool {
	q.mu.RLock()
	defer q.mu.RUnlock()
	return len(q.inFlight) > 0
}

func TestOneChangeUpdatesOnce(t *testing.T) {
	const (
		v1 = "registry.example/app:v1"
		v2 = "registry.example/app:v2"
		v3 = "registry.example/app:v3"
	)
	for _, tt := range []struct {
		name string
		// beforeStart runs while the task is queued behind other work, duringPull while
		// the image is being pulled. A reconcile pass follows each step.
		beforeStart []func(*replacedListMSM)
		duringPull  []func(*replacedListMSM)
		rebuild     bool
		want        []string
	}{
		{name: "passes while the task is queued", rebuild: true, want: []string{v2},
			beforeStart: []func(*replacedListMSM){func(*replacedListMSM) {}, func(*replacedListMSM) {}}},
		{name: "same list during the pull", want: []string{v2},
			duringPull: []func(*replacedListMSM){func(m *replacedListMSM) { m.receive(v2, false) }}},
		{name: "new image while the task is queued", want: []string{v3},
			beforeStart: []func(*replacedListMSM){func(m *replacedListMSM) { m.receive(v3, false) }}},
		{name: "new image during the pull", want: []string{v2, v3},
			duringPull: []func(*replacedListMSM){func(m *replacedListMSM) { m.receive(v3, false) }}},
		{name: "new rebuild request during the pull", want: []string{v2, v2},
			duringPull: []func(*replacedListMSM){func(m *replacedListMSM) { m.receive(v2, true) }}},
		{name: "rebuild request and a later list during an update", want: []string{v2, v2},
			duringPull: []func(*replacedListMSM){func(m *replacedListMSM) { m.receive(v2, true) }, func(m *replacedListMSM) { m.receive(v2, false) }}},
		{name: "second rebuild request and a later list during the first rebuild", rebuild: true, want: []string{v2, v2},
			duringPull: []func(*replacedListMSM){func(m *replacedListMSM) { m.receive(v2, true) }, func(m *replacedListMSM) { m.receive(v2, false) }}},
		{name: "later list during a rebuild", rebuild: true, want: []string{v2},
			duringPull: []func(*replacedListMSM){func(m *replacedListMSM) { m.receive(v2, false) }}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			openLocalReconcileTestDB(t)
			withRestartClock(t)
			t.Cleanup(func() { statusreporter.GetInstance().ResetProcessManagerStatus() })
			eng := &slowPullEngine{image: v1, pulling: make(chan string), release: make(chan struct{})}
			msm := &replacedListMSM{}
			pm := &ProcessManager{
				engine:              eng,
				engineName:          "edgelet",
				microserviceManager: msm,
				containerManager:    NewContainerManager(eng, msm, "edgelet"),
				logger:              logging.NewModuleLogger("test-process-manager"),
				taskQueue:           NewTaskQueue(10),
			}
			pm.ctx, pm.cancel = context.WithCancel(context.Background())
			pass := func() { pm.reconcileControllerMicroservices(nil, &reconcileCycleStats{}) }

			msm.receive(v2, tt.rebuild)
			pass()
			for _, step := range tt.beforeStart {
				step(msm)
				pass()
			}
			// The worker reports each finished task, so that the test does not depend on
			// how long one takes.
			finished := make(chan struct{})
			pm.wg.Add(1)
			go func() {
				defer pm.wg.Done()
				for {
					task, ok := pm.taskQueue.Get(pm.ctx)
					if !ok {
						return
					}
					pm.runTask(task)
					select {
					case finished <- struct{}{}:
					case <-pm.ctx.Done():
						return
					}
				}
			}()
			defer pm.wg.Wait()
			defer pm.cancel()

			steps := tt.duringPull
			timeout := time.After(60 * time.Second)
			for ended := false; !ended; {
				select {
				case <-eng.pulling:
					for _, step := range steps {
						step(msm)
						pass()
					}
					steps = nil
					eng.release <- struct{}{}
				case <-finished:
					// Only a marked microservice is reconciled, as between two full passes.
					if marked := pm.takeReconcileDirty(); len(marked) > 0 {
						pm.reconcileControllerMicroservices(marked, &reconcileCycleStats{})
					}
					// A next update waits in its pull, so it is still in flight here.
					ended = !updateInFlight(pm.taskQueue)
				case <-timeout:
					t.Fatal("the updates do not end")
				}
			}

			eng.mu.Lock()
			defer eng.mu.Unlock()
			if len(eng.created) != len(tt.want) {
				t.Fatalf("created %v, want %v", eng.created, tt.want)
			}
			for i := range tt.want {
				if eng.created[i] != tt.want[i] {
					t.Fatalf("created %v, want %v", eng.created, tt.want)
				}
			}
		})
	}
}

// staleListMSM finishes a rebuild between the moment a pass reads the list and the moment
// it looks at the microservice.
type staleListMSM struct {
	replacedListMSM
	afterRead func()
}

func (m *staleListMSM) GetLatestMicroservices() []*models.Microservice {
	list := m.replacedListMSM.GetLatestMicroservices()
	m.afterRead()
	return list
}

func TestPassWithAnOlderListDoesNotRepeatARebuild(t *testing.T) {
	openLocalReconcileTestDB(t)
	withRestartClock(t)
	t.Cleanup(func() { statusreporter.GetInstance().ResetProcessManagerStatus() })
	const image = "registry.example/app:v1"
	eng := &slowPullEngine{image: image}
	msm := &staleListMSM{}
	pm := &ProcessManager{
		engine:              eng,
		engineName:          "edgelet",
		microserviceManager: msm,
		containerManager:    NewContainerManager(eng, msm, "edgelet"),
		logger:              logging.NewModuleLogger("test-process-manager"),
		taskQueue:           NewTaskQueue(10),
	}
	msm.receive(image, true)
	running := msm.FindLatestMicroserviceByUUID("")
	msm.receive(image, false)
	msm.afterRead = func() {
		msm.receive(image, false)
		running.FinishRebuild()
	}
	pm.reconcileControllerMicroservices(nil, &reconcileCycleStats{})
	if tasks := drainTasks(pm.taskQueue); len(tasks) != 0 {
		t.Fatalf("queued %d tasks for a rebuild that was done", len(tasks))
	}
}

// A due retry and the pass that its deadline wakes must not both queue the update, and
// the retry keeps its attempt count, so that the limit of attempts is reached.
func TestDueRetryIsQueuedOnce(t *testing.T) {
	clk := withRestartClock(t)
	openLocalReconcileTestDB(t)
	pm, ms, eng := newBackoffReconcilePM(t, "ms-retry-once")
	eng.configDrifted = true
	pm.finishTask(NewContainerTask(TaskActionUpdate, ms.MicroserviceUUID), context.DeadlineExceeded)
	clk.Advance(time.Minute)

	pm.addReconcileDirty(ms.MicroserviceUUID)
	pm.reconcileScheduled(&reconcileCycleStats{})

	tasks := drainTasks(pm.taskQueue)
	if len(tasks) != 1 || tasks[0].Retries != 1 {
		t.Fatalf("queued %d tasks, want the retry only", len(tasks))
	}
}

func TestDeleteIsNotHeldByAnUpdate(t *testing.T) {
	withRestartClock(t)
	pm, ms, _ := newBackoffReconcilePM(t, "ms-delete")
	pm.taskQueue.Add(NewContainerTask(TaskActionUpdate, ms.MicroserviceUUID))
	ms.Delete = true
	pm.handleLatestMicroservices(&reconcileCycleStats{})
	tasks := drainTasks(pm.taskQueue)
	if len(tasks) != 2 || tasks[1].Action != TaskActionRemove {
		t.Fatalf("queued %d tasks, want the update and the removal", len(tasks))
	}
}

// stepTask runs the next queued task like checkTasks does.
func stepTask(t *testing.T, pm *ProcessManager) *ContainerTask {
	t.Helper()
	if pm.taskQueue.Size() == 0 {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	task, _ := pm.taskQueue.Get(ctx)
	pm.runTask(task)
	return task
}

// An update that fails while the old container still runs is tried once per wait, and
// the limit of attempts is reached.
func TestFailingUpdateReachesTheLimit(t *testing.T) {
	clk := withRestartClock(t)
	openLocalReconcileTestDB(t)
	pm, ms, eng := newBackoffReconcilePM(t, "ms-limit")
	ms.RegistryID = 1
	pm.reconcileNow = func() time.Time { return time.Unix(1, 0) } // no full pass
	eng.configDrifted = true
	eng.removeErr = errors.New("device busy")

	pm.addReconcileDirty(ms.MicroserviceUUID)
	var retries []int
	for range maxTaskRetries + 3 {
		pm.reconcileScheduled(&reconcileCycleStats{})
		for task := stepTask(t, pm); task != nil; task = stepTask(t, pm) {
			retries = append(retries, task.Retries)
			if pm.reconcileHasDirty() {
				t.Fatalf("a failed attempt starts the next one at once, attempts %v", retries)
			}
		}
		clk.Advance(restartBackoffCap)
		if len(retries) <= maxTaskRetries {
			pm.addReconcileDirty(ms.MicroserviceUUID) // the deadline of the retry
		}
	}
	if countOp(eng.ops, "remove") != len(retries) || len(retries) != maxTaskRetries+1 {
		t.Fatalf("%d attempts, want %d", len(retries), maxTaskRetries+1)
	}
}

func TestDueRetryOfADeletedMicroserviceIsDropped(t *testing.T) {
	clk := withRestartClock(t)
	pm, ms, _ := newBackoffReconcilePM(t, "ms-deleted")
	pm.finishTask(NewContainerTask(TaskActionUpdate, ms.MicroserviceUUID), errors.New("failed"))
	clk.Advance(time.Minute)
	ms.Delete = true
	pm.addReconcileDirty(ms.MicroserviceUUID)
	pm.reconcileScheduled(&reconcileCycleStats{})
	tasks := drainTasks(pm.taskQueue)
	if len(tasks) != 1 || tasks[0].Action != TaskActionRemove {
		t.Fatalf("queued %d tasks, want the removal only", len(tasks))
	}
}

func TestSuccessfulUpdateDropsAWaitingRetry(t *testing.T) {
	clk := withRestartClock(t)
	openLocalReconcileTestDB(t)
	pm, ms, _ := newBackoffReconcilePM(t, "ms-old-retry")
	ms.RegistryID = 1
	pm.finishTask(NewContainerTask(TaskActionUpdate, ms.MicroserviceUUID), errors.New("failed"))
	pm.addTask(NewContainerTask(TaskActionUpdate, ms.MicroserviceUUID))
	stepTask(t, pm)
	clk.Advance(time.Minute)
	if queued := pm.enqueueDueRetries(); len(queued) != 0 {
		t.Fatal("the old retry updates the new container again")
	}
}

// The image is corrected while the wrong one is being pulled.
func TestCorrectedImageDoesNotWaitForTheFailedOne(t *testing.T) {
	withRestartClock(t)
	pm, ms, eng := newBackoffReconcilePM(t, "ms-corrected")
	eng.configDrifted = true
	task := NewContainerTask(TaskActionUpdate, ms.MicroserviceUUID)
	task.image = "nginx:wrong"
	pm.finishTask(task, newImagePullMiss("nginx:wrong", errors.New("not found")))
	pm.handleLatestMicroservices(&reconcileCycleStats{})
	if tasks := drainTasks(pm.taskQueue); len(tasks) != 1 {
		t.Fatalf("queued %d tasks, want the update to the corrected image", len(tasks))
	}
}
