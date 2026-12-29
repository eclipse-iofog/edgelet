package processmanager

import (
	"context"
	"sync"
)

// TaskQueue manages container tasks in a thread-safe queue.
// It holds at most one ADD or UPDATE task per microservice, queued or running.
type TaskQueue struct {
	tasks chan *ContainerTask
	mu    sync.RWMutex
	// inFlight has the microservices with a queued or running ADD or UPDATE task.
	// The value is true when the microservice must be reconciled again afterwards.
	inFlight map[string]bool
	closed   bool
}

// NewTaskQueue creates a new TaskQueue with the specified buffer size
func NewTaskQueue(bufferSize int) *TaskQueue {
	return &TaskQueue{
		tasks:    make(chan *ContainerTask, bufferSize),
		inFlight: make(map[string]bool),
	}
}

// Add adds a task to the queue and reports whether it was added. A second ADD or
// UPDATE task for a microservice is not added until Done is called for the first one.
// The task is also dropped if the queue is full (capacity = 100); this should never
// happen under normal operating conditions.
func (q *TaskQueue) Add(task *ContainerTask) bool {
	q.mu.Lock()
	defer q.mu.Unlock()

	if _, busy := q.inFlight[task.MicroserviceUUID]; busy && task.createsContainer() {
		return false
	}
	select {
	case q.tasks <- task:
	default:
		// Queue full — drop task rather than block.
		return false
	}
	if task.createsContainer() {
		q.inFlight[task.MicroserviceUUID] = false
	}
	return true
}

// Requeue puts a task that was taken from the queue at its end again. The task stays in
// flight. It reports false when the queue is full or closed.
func (q *TaskQueue) Requeue(task *ContainerTask) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return false
	}
	select {
	case q.tasks <- task:
		return true
	default:
		return false
	}
}

// SkipInFlight reports whether an ADD or UPDATE task of the microservice is queued or
// running, and notes that the microservice must be reconciled again after the task.
func (q *TaskQueue) SkipInFlight(microserviceUUID string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, busy := q.inFlight[microserviceUUID]; !busy {
		return false
	}
	q.inFlight[microserviceUUID] = true
	return true
}

// Done ends a task that was taken from the queue. It reports whether the microservice
// must be reconciled again, because a pass saw it while the task was in flight.
func (q *TaskQueue) Done(task *ContainerTask) (skipped bool) {
	if !task.createsContainer() {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	skipped = q.inFlight[task.MicroserviceUUID]
	delete(q.inFlight, task.MicroserviceUUID)
	return skipped
}

// Get blocks until a task is available or the context is canceled.
// Returns (task, true) on success and (nil, false) when the context is done.
func (q *TaskQueue) Get(ctx context.Context) (*ContainerTask, bool) {
	select {
	case <-ctx.Done():
		return nil, false
	case task := <-q.tasks:
		return task, true
	}
}

// TryGet attempts to retrieve a task from the queue without blocking.
// The task is done with that: the caller does not call Done.
func (q *TaskQueue) TryGet() (*ContainerTask, bool) {
	select {
	case task := <-q.tasks:
		q.Done(task)
		return task, true
	default:
		return nil, false
	}
}

// Size returns the current number of tasks in the queue.
func (q *TaskQueue) Size() int {
	q.mu.RLock()
	defer q.mu.RUnlock()
	return len(q.tasks)
}

// Close closes the task queue channel.
func (q *TaskQueue) Close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	close(q.tasks)
}
