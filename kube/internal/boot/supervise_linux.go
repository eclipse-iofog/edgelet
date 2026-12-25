//go:build linux && cgo

package boot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// ErrContainerd is the reason the server stops when containerd cannot be kept
// running.
var ErrContainerd = errors.New("containerd keeps failing")

const (
	// restartDelay is the time between an exit of containerd and its restart.
	restartDelay = time.Second
	// maxExits is the number of exits within exitWindow that ends the server.
	maxExits   = 5
	exitWindow = 5 * time.Minute
	// readyTimeout is how long containerd gets to answer after a start.
	readyTimeout = 45 * time.Second
	// probeInterval is the time between two checks that containerd answers.
	probeInterval = 10 * time.Second
	// hangTimeout is how long containerd can go without an answer.
	hangTimeout = 2 * time.Minute
)

// child is a containerd process.
type child interface {
	Pid() int
	Exited() <-chan struct{}
	Status() string
	Kill()
	Stop()
}

// supervisor keeps one containerd process running until ctx ends.
type supervisor struct {
	// start prepares the shims and starts containerd.
	start func(ctx context.Context) (child, error)
	// probe returns an error when containerd does not answer.
	probe func(ctx context.Context) error
	// fail receives the reason when containerd cannot be kept running.
	fail func(error)
	log  io.Writer

	restartDelay, exitWindow, readyTimeout, probeInterval, hangTimeout time.Duration

	mu    sync.Mutex
	child child
	exits []time.Time
	// answered is the time of the child's last answer, zero before the first.
	answered time.Time
}

func (s *supervisor) current() child {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.child
}

// run watches containerd and starts it again when it exits or hangs. The
// child is stopped when ctx ends. The first start is done by the caller.
func (s *supervisor) run(ctx context.Context) {
	for ctx.Err() == nil {
		s.watch(ctx)
		if ctx.Err() != nil {
			break
		}
		if err := s.restart(ctx); err != nil && ctx.Err() == nil {
			s.fail(err)
			break
		}
	}
	s.current().Stop()
}

// watch returns when the child has exited or ctx ends. It kills a child that
// answered before and then gives no answer for hangTimeout.
func (s *supervisor) watch(ctx context.Context) {
	running := s.current()
	ticker := time.NewTicker(s.probeInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-running.Exited():
			_, _ = fmt.Fprintf(s.log, "edgelet-kube: containerd exited: %s\n", running.Status())
			return
		case <-ticker.C:
		}
		err := s.probe(ctx)
		switch {
		case err == nil:
			s.answered = time.Now()
		case ctx.Err() != nil || s.answered.IsZero():
		case time.Since(s.answered) >= s.hangTimeout:
			_, _ = fmt.Fprintf(s.log, "edgelet-kube: containerd gave no answer for %s, killing it: %v\n", s.hangTimeout, err)
			running.Kill()
		}
	}
}

// restart starts containerd again and waits until it answers.
func (s *supervisor) restart(ctx context.Context) error {
	now := time.Now()
	recent := s.exits[:0]
	for _, at := range s.exits {
		if now.Sub(at) < s.exitWindow {
			recent = append(recent, at)
		}
	}
	s.exits = append(recent, now)
	if len(s.exits) >= maxExits {
		return fmt.Errorf("%w: %d exits in %s", ErrContainerd, len(s.exits), s.exitWindow)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(s.restartDelay):
	}
	next, err := s.start(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrContainerd, err)
	}
	s.mu.Lock()
	s.child = next
	s.mu.Unlock()
	s.answered = time.Time{}
	return s.waitReady(ctx, next)
}

// waitReady returns when the child answers or has exited. An exit is left to
// watch.
func (s *supervisor) waitReady(ctx context.Context, next child) error {
	deadline := time.Now().Add(s.readyTimeout)
	for {
		err := s.probe(ctx)
		if err == nil {
			s.answered = time.Now()
			_, _ = fmt.Fprintf(s.log, "edgelet-kube: containerd is running again, pid %d\n", next.Pid())
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%w: not ready after %s: %w", ErrContainerd, s.readyTimeout, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-next.Exited():
			return nil
		case <-time.After(min(200*time.Millisecond, s.readyTimeout/4)):
		}
	}
}
