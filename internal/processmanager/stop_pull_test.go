package processmanager

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/runtimestate"
	"github.com/eclipse-iofog/edgelet/internal/statusreporter"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
)

// blockedPullEngine behaves like a registry or a containerd that gives no
// answer: a pull ends only with its context.
type blockedPullEngine struct {
	lifecycleTestEngine
	mu      sync.Mutex
	started chan struct{}
	once    sync.Once
	removed int
}

func (e *blockedPullEngine) PullImage(_ string, _ *models.Registry, opts *engine.PullImageOptions) error {
	e.once.Do(func() { close(e.started) })
	if opts == nil || opts.Ctx == nil {
		select {}
	}
	<-opts.Ctx.Done()
	return errors.New("containerd is unavailable")
}

func (e *blockedPullEngine) CreateContainer(ms *models.Microservice, host string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.lifecycleTestEngine.CreateContainer(ms, host)
}

func (e *blockedPullEngine) RemoveContainer(string, bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.removed++
	return nil
}

func (e *blockedPullEngine) counts() (created, removed int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return countOp(e.ops, "create"), e.removed
}

func TestStop_EndsABlockedPullWithoutStartingAContainer(t *testing.T) {
	remote := models.NewRegistry(1, "https://registry.example", false, "", "", "")
	ms := func() *models.Microservice {
		m := models.NewMicroservice("ms-blocked", "registry.example/app:v1")
		m.RegistryID = 1
		return m
	}
	cases := map[string]func(*ProcessManager) error{
		"local launch": func(pm *ProcessManager) error {
			_, err := pm.LaunchLocalMicroservice(ms(), remote, "10.0.0.1")
			return err
		},
		"add": func(pm *ProcessManager) error {
			return pm.containerManager.createContainer(pm.ctx, ms())
		},
		"recreate": func(pm *ProcessManager) error {
			_, err := pm.containerManager.RecreateContainer(pm.ctx, ms(), RecreateOptions{PullImage: true})
			return err
		},
		"controller image": func(pm *ProcessManager) error {
			return pm.ensureControllerImage(ms(), remote, true)
		},
		"image pull request": func(pm *ProcessManager) error {
			return pm.PullImage("registry.example/app:v1", remote, "")
		},
	}
	for name, call := range cases {
		t.Run(name, func(t *testing.T) {
			openLocalReconcileTestDB(t)
			t.Cleanup(func() { statusreporter.GetInstance().ResetProcessManagerStatus() })
			eng := &blockedPullEngine{started: make(chan struct{})}
			eng.workload = labeledWorkload("cid-old", "ms-blocked")
			msm := &lifecycleTestMSM{registry: remote}
			pm := &ProcessManager{
				engine:              eng,
				engineName:          "edgelet",
				microserviceManager: msm,
				containerManager:    NewContainerManager(eng, msm, "edgelet"),
				logger:              logging.NewModuleLogger("test-process-manager"),
				taskQueue:           NewTaskQueue(4),
			}
			pm.ctx, pm.cancel = context.WithCancel(context.Background())

			var err error
			pm.wg.Add(1)
			go func() {
				defer pm.wg.Done()
				err = call(pm)
			}()
			select {
			case <-eng.started:
			case <-time.After(5 * time.Second):
				t.Fatal("the pull did not start")
			}

			stopped := make(chan struct{})
			go func() {
				_ = pm.Stop()
				close(stopped)
			}()
			select {
			case <-stopped:
			case <-time.After(5 * time.Second):
				t.Fatal("stop waits for the pull")
			}
			if !errors.Is(err, engine.ErrReconcilePaused) {
				t.Fatalf("err = %v, want a pause", err)
			}
			if created, removed := eng.counts(); created != 0 || removed != 0 {
				t.Fatalf("created %d and removed %d containers during the stop", created, removed)
			}
		})
	}
}

func TestPullImageUntilStop_KeepsTheErrorOfAFailedPull(t *testing.T) {
	denied := errors.New("denied")
	eng := &lifecycleTestEngine{pullErr: denied}
	err := pullImageUntilStop(context.Background(), eng, "app:v1", nil, &engine.PullImageOptions{})
	if !errors.Is(err, denied) || errors.Is(err, engine.ErrReconcilePaused) {
		t.Fatalf("err = %v, want the registry error", err)
	}
}

// The data plane stops the microservices itself. The daemon gets their exit
// events before its next tick and must not start them again.
func TestRuntimeExit_DuringDataPlaneStopDoesNotRestart(t *testing.T) {
	pm, eng, _ := newRuntimeEventPM(t)
	eng.status = exitingStatus("cid-a", "CRI reason=Completed exitCode=0 message=exited")
	prevPath, prevReady := dataPlaneDrainHoldPath(), dataPlaneSocketReady
	SetDataPlaneDrainHoldPath(filepath.Join(t.TempDir(), "drain-active"))
	dataPlaneSocketReady = func() bool { return true }
	t.Cleanup(func() {
		SetDataPlaneDrainHoldPath(prevPath)
		dataPlaneSocketReady = prevReady
		SetQuiesced(false)
		runtimestate.GetState().SetEngineReady(false)
	})
	if err := BeginDataPlaneDrainHold(); err != nil {
		t.Fatalf("begin hold: %v", err)
	}

	pm.ReconcileRuntimeEvent("ms-a", runtimeEventExit)
	pm.reconcileWorkload("ms-b", nil)

	if containers, _, _, _ := eng.calls(); len(containers) != 0 {
		t.Fatalf("reconciled %v while the data plane stops", containers)
	}
	if queued := drainTasks(pm.taskQueue); len(queued) != 0 {
		t.Fatalf("queued %d starts while the data plane stops", len(queued))
	}

	if err := EndDataPlaneDrainHold(); err != nil {
		t.Fatalf("end hold: %v", err)
	}
	ObserveDataPlaneDrainHold()
	pm.reconcileScheduled(&reconcileCycleStats{})
	if containers, _, _, _ := eng.calls(); len(containers) == 0 {
		t.Fatal("the held workloads were not reconciled after the data plane came back")
	}
}

// A stop between the removal of the old Controller container and the start of
// the new one must not leave a record that blocks the next launch.
func TestRecreateControlPlane_PausedLaunchCanStartAgain(t *testing.T) {
	openLocalReconcileTestDB(t)
	t.Cleanup(func() { statusreporter.GetInstance().ResetProcessManagerStatus() })
	eng := &recreateTestEngine{lifecycleTestEngine: lifecycleTestEngine{
		workload:  labeledWorkload("cid-old", "cp-paused"),
		createErr: engine.ErrReconcilePaused,
	}}
	msm := &lifecycleTestMSM{registry: &models.Registry{URL: "from_cache"}}
	pm := &ProcessManager{
		engine:              eng,
		engineName:          "edgelet",
		microserviceManager: msm,
		containerManager:    NewContainerManager(eng, msm, "edgelet"),
		logger:              logging.NewModuleLogger("test-process-manager"),
		ctx:                 context.Background(),
	}
	nowSec := time.Now().Unix()
	item := &models.ControlPlaneDeployment{
		ControllerUUID:     "cp-paused",
		ManifestYAML:       minimalControlPlaneManifestYAML(),
		RuntimeState:       "starting",
		Generation:         2,
		ObservedGeneration: 1,
		LastStartAttemptAt: nowSec,
	}

	err := pm.recreateControlPlaneDeployment(item, false, nowSec)
	if !errors.Is(err, engine.ErrReconcilePaused) {
		t.Fatalf("err = %v, want a pause", err)
	}
	if eng.removeCalls != 1 {
		t.Fatalf("removed %d containers, want the old one", eng.removeCalls)
	}
	if controlPlaneLaunchInFlight(item, nowSec) {
		t.Fatalf("state %q still counts as a launch in flight", item.RuntimeState)
	}
	if item.FailureCount != 0 {
		t.Fatalf("a pause counted as %d failures", item.FailureCount)
	}
}

// A launch that Edgelet was busy with when it stopped must not hold back the
// launch after the next start.
func TestLaunchInFlight_EndsWithTheProcess(t *testing.T) {
	prev := processManagerStartedAt.Load()
	t.Cleanup(func() { processManagerStartedAt.Store(prev) })
	nowSec := time.Now().Unix()
	processManagerStartedAt.Store(nowSec - 10)

	for _, tc := range []struct {
		name      string
		attemptAt int64
		want      bool
	}{
		{"this run", nowSec - 5, true},
		{"earlier run", nowSec - 60, false},
	} {
		local := &models.LocalDeployedMicroservice{RuntimeState: "starting", Generation: 1, LastStartAttemptAt: tc.attemptAt}
		if got := localDeploymentLaunchInFlight(local, nowSec); got != tc.want {
			t.Errorf("%s: local launch in flight = %v, want %v", tc.name, got, tc.want)
		}
		cp := &models.ControlPlaneDeployment{RuntimeState: "starting", Generation: 1, LastStartAttemptAt: tc.attemptAt}
		if got := controlPlaneLaunchInFlight(cp, nowSec); got != tc.want {
			t.Errorf("%s: control plane launch in flight = %v, want %v", tc.name, got, tc.want)
		}
	}
}
