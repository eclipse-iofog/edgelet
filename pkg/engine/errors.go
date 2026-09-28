package engine

import (
	"errors"
	"fmt"
	"strings"
)

// ErrAdmissionDenied marks an error from a signature-admission decorator: the
// engine refused to create a container for the image it was given. It is not a
// transient failure the next attempt can fix -- the same digest is refused until
// a signature is published or a key is trusted -- so the process manager does
// not spend its quick retries on it.
var ErrAdmissionDenied = errors.New("admission denied")

const (
	// CRIReasonContainerExited is reported by CRI when a dead container object
	// cannot be started and must be recreated.
	CRIReasonContainerExited = "CONTAINER_EXITED"
)

// ErrReconcilePaused is returned when container create must wait because a
// data-plane drain is in progress. It is not a crash.
var ErrReconcilePaused = errors.New("reconcile paused for data-plane drain")

// NonRestartableContainerError signals that a runtime container object is in a
// terminal non-restartable state and must be removed/recreated.
type NonRestartableContainerError struct {
	ContainerID string
	Reason      string
	ExitCode    int32
	Message     string
}

func (e *NonRestartableContainerError) Error() string {
	if e == nil {
		return "non-restartable container"
	}
	return fmt.Sprintf(
		"container %s is non-restartable (reason=%s exitCode=%d message=%q)",
		strings.TrimSpace(e.ContainerID),
		strings.TrimSpace(e.Reason),
		e.ExitCode,
		strings.TrimSpace(e.Message),
	)
}

// IsNonRestartableContainerError returns the typed error if err wraps one.
func IsNonRestartableContainerError(err error) (*NonRestartableContainerError, bool) {
	if err == nil {
		return nil, false
	}
	var target *NonRestartableContainerError
	if errors.As(err, &target) {
		return target, true
	}
	return nil, false
}

// IsNonRestartableCRIReason reports whether the CRI reason indicates terminal
// non-restartable state.
func IsNonRestartableCRIReason(reason string) bool {
	return strings.EqualFold(strings.TrimSpace(reason), CRIReasonContainerExited)
}
