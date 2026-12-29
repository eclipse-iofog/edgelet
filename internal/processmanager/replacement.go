package processmanager

import (
	"strings"
	"sync"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
)

// replacementLocks lets only one caller at a time replace or start the container of a
// microservice. A second one would remove the pod sandbox that the first one has just
// created. The controller container has its own lock, controlPlaneMu.
//
// A command waits for its turn. The monitor and the task queue never wait, because they
// serve all microservices: they leave a note, and the work continues after the unlock.
// The zero value is ready to use.
type replacementLocks struct {
	mu   sync.Mutex
	held map[string]*replacementLock
}

type replacementLock struct {
	waiting   []chan struct{} // commands, in the order in which they came
	tasks     []*ContainerTask
	reconcile bool // a pass skipped the microservice
}

// lock waits until nobody else holds the lock and reports whether it had to wait.
func (l *replacementLocks) lock(uuid string) (waited bool) {
	l.mu.Lock()
	held := l.held[uuid]
	if held == nil {
		l.takeLocked(uuid)
		l.mu.Unlock()
		return false
	}
	turn := make(chan struct{})
	held.waiting = append(held.waiting, turn)
	l.mu.Unlock()
	<-turn
	return true
}

func (l *replacementLocks) takeLocked(uuid string) {
	if l.held == nil {
		l.held = make(map[string]*replacementLock)
	}
	l.held[uuid] = &replacementLock{}
}

// tryLock takes the lock if it is free. If not, it calls note, which records what to do
// after the unlock.
func (l *replacementLocks) tryLock(uuid string, note func(*replacementLock)) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if held := l.held[uuid]; held != nil {
		note(held)
		return false
	}
	l.takeLocked(uuid)
	return true
}

// skipHeld reports whether the lock is held, and notes that the microservice must be
// reconciled after the unlock.
func (l *replacementLocks) skipHeld(uuid string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	held := l.held[uuid]
	if held != nil {
		held.reconcile = true
	}
	return held != nil
}

// unlock gives the lock to the next command. When none waits, it frees the lock and
// returns the notes.
func (l *replacementLocks) unlock(uuid string) (tasks []*ContainerTask, reconcile bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	held := l.held[uuid]
	if held == nil {
		return nil, false
	}
	if len(held.waiting) > 0 {
		close(held.waiting[0])
		held.waiting = held.waiting[1:]
		return nil, false
	}
	delete(l.held, uuid)
	return held.tasks, held.reconcile
}

// LockReplacement keeps everybody else from replacing or starting the container of a
// microservice until unlock is called. It fails when Edgelet stops during the wait.
// RemoveLocalMicroservice does not wait for the lock. The caller must not call
// StartMicroservice or RestartMicroservice in between.
func (pm *ProcessManager) LockReplacement(microserviceUUID string) (unlock func(), err error) {
	unlock, _, err = pm.lockReplacement(microserviceUUID)
	return unlock, err
}

func (pm *ProcessManager) lockReplacement(microserviceUUID string) (unlock func(), waited bool, err error) {
	uuid := strings.TrimSpace(microserviceUUID)
	waited = pm.replacements.lock(uuid)
	if waited && pm.ctx != nil && pm.ctx.Err() != nil {
		pm.unlockReplacement(uuid)
		return nil, true, engine.ErrReconcilePaused // leave the microservice as it is
	}
	return func() { pm.unlockReplacement(uuid) }, waited, nil
}

// lockForCommand is LockReplacement for a start or a restart. It fails when the Controller
// has deleted the microservice. After a failed command, the microservice is reconciled.
func (pm *ProcessManager) lockForCommand(microserviceUUID string) (unlock func(commandErr error), waited bool, err error) {
	free, waited, err := pm.lockReplacement(microserviceUUID)
	if err != nil {
		return nil, waited, err
	}
	if pm.microserviceManager != nil {
		if ms := pm.microserviceManager.FindLatestMicroserviceByUUID(microserviceUUID); ms != nil && ms.Delete {
			free()
			return nil, waited, ErrLocalMicroserviceRemoved
		}
	}
	return func(commandErr error) {
		if commandErr != nil {
			pm.replacements.skipHeld(strings.TrimSpace(microserviceUUID))
		}
		free()
	}, waited, nil
}

// tryLockReplacement is for a reconcile. When the lock is held, the microservice is
// reconciled again after the unlock.
func (pm *ProcessManager) tryLockReplacement(microserviceUUID string) (unlock func(), ok bool) {
	uuid := strings.TrimSpace(microserviceUUID)
	if !pm.replacements.tryLock(uuid, func(held *replacementLock) { held.reconcile = true }) {
		return nil, false
	}
	return func() { pm.unlockReplacement(uuid) }, true
}

// tryLockTask is for a task from the queue. When the lock is held, the task goes back to
// the queue after the unlock. Until then it counts as in flight.
func (pm *ProcessManager) tryLockTask(task *ContainerTask) (unlock func(), ok bool) {
	uuid := strings.TrimSpace(task.MicroserviceUUID)
	if !pm.replacements.tryLock(uuid, func(held *replacementLock) { held.tasks = append(held.tasks, task) }) {
		return nil, false
	}
	return func() { pm.unlockReplacement(uuid) }, true
}

func (pm *ProcessManager) unlockReplacement(uuid string) {
	tasks, reconcile := pm.replacements.unlock(uuid)
	for _, task := range tasks {
		if pm.taskQueue.Requeue(task) {
			continue
		}
		pm.taskQueue.Done(task)
		if pm.microserviceManager != nil && task.createsContainer() {
			if ms := pm.microserviceManager.FindLatestMicroserviceByUUID(uuid); ms != nil {
				ms.SetIsUpdating(false)
			}
		}
		reconcile = true
	}
	if reconcile {
		pm.markReconcile(uuid)
	}
}

// containerID returns the ID of the current container, or "" when there is none.
func (pm *ProcessManager) containerID(microserviceUUID string) string {
	if pm.containerManager == nil {
		return ""
	}
	container, err := pm.containerManager.GetContainerForMicroservice(microserviceUUID)
	if err != nil || container == nil {
		return ""
	}
	return container.ID
}

// runsInNewContainer returns the ID of the container in which the microservice runs, or ""
// when it does not run or still runs in the container earlierID.
func (pm *ProcessManager) runsInNewContainer(microserviceUUID, earlierID string) string {
	id := pm.containerID(microserviceUUID)
	if id == "" || id == earlierID || !pm.containerRuns(id, microserviceUUID) {
		return ""
	}
	return id
}

func (pm *ProcessManager) containerRuns(containerID, microserviceUUID string) bool {
	if pm.engine == nil {
		return false
	}
	status, err := pm.engine.GetContainerStatus(containerID, microserviceUUID)
	return err == nil && status != nil && status.Status == models.MicroserviceStateRunning
}

// alreadyReplaced reports whether an UPDATE task has nothing left to do, because a command
// has restarted the microservice since the task was planned. A requested rebuild or pull always runs.
func (pm *ProcessManager) alreadyReplaced(task *ContainerTask, ms *models.Microservice) bool {
	if task.rebuild || ms.Rebuild || GetRestartStuckChecker().RestartNeedsPull(ms.MicroserviceUUID) {
		return false
	}
	id := pm.containerID(ms.MicroserviceUUID)
	if id == "" || (!task.restart && (task.replaces == "" || id == task.replaces)) {
		return false
	}
	if !pm.containerRuns(id, ms.MicroserviceUUID) {
		return false
	}
	registry, err := resolveRegistryForMicroservice(pm.microserviceManager, ms)
	if err != nil || registry == nil {
		return false
	}
	return pm.engine.AreMicroserviceAndContainerEqual(id, ms, registry)
}

// startCreatedContainer starts a container that was created and not started. It reports
// ran=false when a command is replacing the container or has started it in the meantime.
func (pm *ProcessManager) startCreatedContainer(ms *models.Microservice, container *engine.Container) (ran bool, err error) {
	unlock, ok := pm.tryLockReplacement(ms.MicroserviceUUID)
	if !ok {
		return false, nil
	}
	defer unlock()
	if status, err := pm.engine.GetContainerStatus(container.ID, ms.MicroserviceUUID); err != nil || status == nil || status.Status != models.MicroserviceStateCreated {
		pm.markReconcile(ms.MicroserviceUUID)
		return false, nil
	}
	return true, pm.containerManager.StartContainerByMicroserviceUUID(pm.reconcileOperationContext(ms.MicroserviceUUID), ms.MicroserviceUUID)
}
