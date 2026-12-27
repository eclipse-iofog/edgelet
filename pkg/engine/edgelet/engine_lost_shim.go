//go:build linux

package edgelet

import (
	"context"
	"time"

	"github.com/containerd/errdefs"

	"github.com/eclipse-iofog/edgelet/internal/workloadmeta"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
)

const (
	lostTaskPollInterval = 100 * time.Millisecond
	lostTaskWait         = 5 * time.Second
)

// handleSandboxExit looks after the microservice of a pod sandbox that has
// ended. When a shim dies, containerd sends an exit event for the sandbox only,
// although it has lost the container of the microservice too.
func (e *Engine) handleSandboxExit(ctx context.Context, sandboxID string) {
	msUUID, workload := e.workloadOfSandbox(ctx, sandboxID)
	if workload == nil || !e.waitTaskGone(ctx, workload.ID) {
		return
	}
	log.Warnf("Containerd has lost the container of microservice %s, its shim has ended", msUUID)
	e.lostContainers.Store(workload.ID, struct{}{})
	e.deliverRuntimeWake(msUUID, runtimeWakeExit)
	e.emitContainerRuntimeWatchEvent(workload.ID, msUUID, runtimeWakeExit, 0, "ShimExited")
	// The processes would run on until the replacement is due.
	if err := stopContainerProcesses(workload.ID); err != nil {
		log.Warnf("Microservice %s: %v", msUUID, err)
	}
}

// workloadOfSandbox returns no container when the ID is not that of a sandbox,
// or when its microservice was removed or already has another sandbox.
func (e *Engine) workloadOfSandbox(ctx context.Context, sandboxID string) (string, *engine.Container) {
	if e.client == nil {
		return "", nil
	}
	c, err := e.client.LoadContainer(ctx, sandboxID)
	if err != nil || !isSandboxContainer(ctx, c) {
		return "", nil
	}
	info, err := c.Info(ctx)
	if err != nil {
		return "", nil
	}
	msUUID := workloadmeta.MicroserviceUIDFromLabels(info.Labels)
	if msUUID == "" {
		return "", nil
	}
	workload, err := e.GetContainer(msUUID)
	if err != nil || workload == nil {
		return "", nil
	}
	if id, _ := e.GetContainerSandboxID(workload.ID); id != sandboxID {
		return "", nil
	}
	return msUUID, workload
}

// waitTaskGone reports whether containerd drops the task of a container. That can
// come shortly after the event of its sandbox.
func (e *Engine) waitTaskGone(ctx context.Context, containerID string) bool {
	ctx, cancel := context.WithTimeout(ctx, lostTaskWait)
	defer cancel()
	for {
		if _, err := e.taskState(ctx, containerID); errdefs.IsNotFound(err) {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(lostTaskPollInterval):
		}
	}
}
