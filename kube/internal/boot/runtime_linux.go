//go:build linux && cgo

package boot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/eclipse-iofog/edgelet-kube/internal/containerd"
)

// ErrRunning reports that a server still uses the containerd socket.
var ErrRunning = errors.New("the edgelet-kube server is running, stop its service first")

// leaveTimeout is how long the containerd of an ended server gets to stop.
const leaveTimeout = 15 * time.Second

// StartRuntime starts containerd alone, for a command that works on the pods
// while the server is stopped. The caller calls the returned function to stop
// it. Pods keep running after that.
func StartRuntime(ctx context.Context, cfg Config) (socket string, stop func(), err error) {
	socket, _, state, _, _ := cfg.paths()
	if err := waitGone(ctx, func(ctx context.Context) error {
		_, err := containerd.RuntimeVersion(ctx, socket)
		return err
	}, leaveTimeout); err != nil {
		return "", nil, err
	}
	if err := os.MkdirAll(state, 0o755); err != nil { // #nosec G301 -- containerd and CNI traverse this directory
		return "", nil, fmt.Errorf("create runtime directory %s: %w", state, err)
	}
	log := cfg.Log
	if log == nil {
		log = os.Stderr
	}
	containerd.PrepareShims(ctx, state, log)
	child, err := containerd.StartChild(childArgs(cfg), log, log)
	if err != nil {
		return "", nil, err
	}
	ready, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-child.Exited():
			cancel()
		case <-ready.Done():
		}
	}()
	if err := waitReady(ready, socket); err != nil {
		child.Stop()
		if ctx.Err() == nil && errors.Is(err, context.Canceled) {
			err = fmt.Errorf("containerd did not start: %s", child.Status())
		}
		return "", nil, err
	}
	return socket, child.Stop, nil
}

// waitGone returns once nothing answers. An ended server can leave its
// containerd for a few seconds.
func waitGone(ctx context.Context, answers func(context.Context) error, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	for answers(ctx) == nil {
		if time.Now().After(deadline) {
			return ErrRunning
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(500*time.Millisecond, limit/4)):
		}
	}
	return nil
}
