//go:build linux

package resourceconsumption

import (
	"slices"
	"time"

	"github.com/eclipse-iofog/edgelet/pkg/containerd"
)

const runtimePIDsMaxAge = time.Minute

func (rcm *Manager) embeddedRuntimePIDs() []int {
	if rcm.runtimePIDReader != nil {
		return rcm.runtimePIDReader()
	}
	// Finding the process reads the command line of every process on the host, so the
	// result is used again until it is old or the process has ended.
	if len(rcm.runtimePIDs) > 0 && time.Since(rcm.runtimePIDsAt) < runtimePIDsMaxAge &&
		!slices.ContainsFunc(rcm.runtimePIDs, func(pid int) bool { return !containerd.IsEmbeddedContainerdChild(pid) }) {
		return rcm.runtimePIDs
	}
	pids, err := containerd.FindEmbeddedContainerdChildPIDs()
	if err != nil || len(pids) == 0 {
		rcm.runtimePIDs = nil
		return nil
	}
	rcm.runtimePIDs, rcm.runtimePIDsAt = pids, time.Now()
	return pids
}
