package processmanager

// TaskAction represents the type of container task
type TaskAction string

const (
	TaskActionAdd               TaskAction = "ADD"
	TaskActionUpdate            TaskAction = "UPDATE"
	TaskActionRemove            TaskAction = "REMOVE"
	TaskActionRemoveWithCleanup TaskAction = "REMOVE_WITH_CLEAN_UP"
	TaskActionStop              TaskAction = "STOP"
	TaskActionCreateExec        TaskAction = "CREATE_EXEC"
	TaskActionGetExecStatus     TaskAction = "GET_EXEC_STATUS"
	TaskActionKillExec          TaskAction = "KILL_EXEC"
)

// ContainerTask represents a task to be executed on a container
type ContainerTask struct {
	Action           TaskAction
	MicroserviceUUID string
	OperationID      string // correlation id for structured logging (set on first execute)
	Retries          int
	Command          []string
	ExecID           string
	image            string // image of the microservice when the task ran
	restart          bool   // replaces a stopped container that nobody asked to change
	rebuild          bool   // the Controller asked for a rebuild when the task was planned
	replaces         string // container that an UPDATE was planned for
	// Callback for exec sessions (will be implemented when we add exec support)
	// Callback ExecSessionCallback
}

// NewContainerTask creates a new ContainerTask
func NewContainerTask(action TaskAction, microserviceUUID string) *ContainerTask {
	return &ContainerTask{
		Action:           action,
		MicroserviceUUID: microserviceUUID,
		Retries:          0,
	}
}

// NewContainerTaskWithExec creates a new ContainerTask for exec operations
func NewContainerTaskWithExec(action TaskAction, microserviceUUID string, command []string) *ContainerTask {
	return &ContainerTask{
		Action:           action,
		MicroserviceUUID: microserviceUUID,
		Command:          command,
		Retries:          0,
	}
}

// IncrementRetries increments the retry count
func (t *ContainerTask) IncrementRetries() {
	t.Retries++
}

// onlyStarts reports whether the task starts a container and replaces none that runs. It
// frees no port and no volume, so such tasks can run at the same time.
func (t *ContainerTask) onlyStarts() bool {
	return t.Action == TaskActionAdd || t.restart
}

// createsContainer reports whether the task creates the container of its microservice.
func (t *ContainerTask) createsContainer() bool {
	return t.Action == TaskActionAdd || t.Action == TaskActionUpdate
}
