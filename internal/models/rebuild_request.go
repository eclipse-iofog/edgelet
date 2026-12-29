package models

import "sync/atomic"

// rebuildRequest is a rebuild request that more than one copy of a microservice carries.
// The Controller sends a request in one list only, and every list has new copies.
type rebuildRequest struct {
	done atomic.Bool
}

// KeepRebuildRequest takes over the rebuild request of the copy that m replaces when that
// request is not done yet. A request that m has itself is a new one and stays separate.
func (m *Microservice) KeepRebuildRequest(replaced *Microservice) {
	if replaced == nil || replaced == m || m.Rebuild || m.Delete {
		return
	}
	replaced.mu.Lock()
	if !replaced.Rebuild {
		replaced.mu.Unlock()
		return
	}
	if replaced.rebuildRequest == nil {
		replaced.rebuildRequest = &rebuildRequest{}
	}
	request := replaced.rebuildRequest
	replaced.mu.Unlock()

	m.mu.Lock()
	defer m.mu.Unlock()
	m.Rebuild = true
	m.rebuildRequest = request
}

// FinishRebuild ends the rebuild request of m after its container was created and started.
func (m *Microservice) FinishRebuild() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Rebuild = false
	if m.rebuildRequest != nil {
		m.rebuildRequest.done.Store(true)
		m.rebuildRequest = nil
	}
}

// DropFinishedRebuild clears a rebuild request that was finished on another copy. It
// reports whether there was one.
func (m *Microservice) DropFinishedRebuild() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rebuildRequest == nil || !m.rebuildRequest.done.Load() {
		return false
	}
	m.Rebuild = false
	m.rebuildRequest = nil
	return true
}
