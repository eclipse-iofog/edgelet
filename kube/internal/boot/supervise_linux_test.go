//go:build linux && cgo

package boot

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeChild struct {
	once    sync.Once
	exited  chan struct{}
	stopped atomic.Bool
	killed  atomic.Bool
}

func newFakeChild() *fakeChild { return &fakeChild{exited: make(chan struct{})} }

func (c *fakeChild) end()                    { c.once.Do(func() { close(c.exited) }) }
func (*fakeChild) Pid() int                  { return 1 }
func (c *fakeChild) Exited() <-chan struct{} { return c.exited }
func (*fakeChild) Status() string            { return "signal: killed" }
func (c *fakeChild) Kill()                   { c.killed.Store(true); c.end() }
func (c *fakeChild) Stop()                   { c.stopped.Store(true); c.end() }

// harness runs a supervisor on fake children with short times.
type harness struct {
	*supervisor
	started chan *fakeChild
	failed  chan error
	silent  atomic.Bool
	done    chan struct{}
	cancel  context.CancelFunc
}

func supervise(t *testing.T, change func(*harness)) (*harness, *fakeChild) {
	t.Helper()
	h := &harness{started: make(chan *fakeChild, 20), failed: make(chan error, 1), done: make(chan struct{})}
	first := newFakeChild()
	h.supervisor = &supervisor{
		child: first,
		start: func(context.Context) (child, error) {
			next := newFakeChild()
			h.started <- next
			return next, nil
		},
		probe: func(context.Context) error {
			if h.silent.Load() {
				return errors.New("no answer")
			}
			return nil
		},
		fail:          func(err error) { h.failed <- err },
		log:           io.Discard,
		restartDelay:  time.Millisecond,
		exitWindow:    time.Minute,
		readyTimeout:  time.Second,
		probeInterval: 5 * time.Millisecond,
		hangTimeout:   50 * time.Millisecond,
	}
	if change != nil {
		change(h)
	}
	ctx, cancel := context.WithCancel(t.Context())
	h.cancel = cancel
	go func() {
		defer close(h.done)
		h.run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-h.done
	})
	return h, first
}

func receive[T any](t *testing.T, from <-chan T, what string) T {
	t.Helper()
	select {
	case value := <-from:
		return value
	case <-time.After(5 * time.Second):
		t.Fatalf("no %s", what)
		panic("unreachable")
	}
}

func TestContainerdIsStartedAgainAfterAnExit(t *testing.T) {
	h, first := supervise(t, nil)
	first.end()
	second := receive(t, h.started, "restart")
	second.end()
	third := receive(t, h.started, "second restart")
	h.cancel()
	receive(t, h.done, "end")
	if !third.stopped.Load() {
		t.Fatal("the running child was not stopped")
	}
	if len(h.failed) != 0 {
		t.Fatal(<-h.failed)
	}
}

func TestStopDoesNotRestartContainerd(t *testing.T) {
	h, first := supervise(t, func(h *harness) { h.restartDelay = time.Hour })
	h.cancel()
	receive(t, h.done, "end")
	if !first.stopped.Load() || len(h.started) != 0 {
		t.Fatalf("stopped %t, restarts %d", first.stopped.Load(), len(h.started))
	}
}

func TestStopDuringTheRestartDelay(t *testing.T) {
	h, first := supervise(t, func(h *harness) { h.restartDelay = time.Hour })
	first.end()
	time.Sleep(20 * time.Millisecond)
	h.cancel()
	receive(t, h.done, "end")
	if len(h.started) != 0 || len(h.failed) != 0 {
		t.Fatalf("restarts %d, failures %d", len(h.started), len(h.failed))
	}
}

func TestServerFailsAfterTooManyExits(t *testing.T) {
	h, first := supervise(t, nil)
	first.end()
	for range maxExits - 1 {
		receive(t, h.started, "restart").end()
	}
	if err := receive(t, h.failed, "failure"); !errors.Is(err, ErrContainerd) {
		t.Fatal(err)
	}
	receive(t, h.done, "end")
	if len(h.started) != 0 {
		t.Fatal("containerd was started after the failure")
	}
}

func TestOldExitsAreNotCounted(t *testing.T) {
	h, first := supervise(t, func(h *harness) { h.exitWindow = time.Nanosecond })
	first.end()
	for range 3 * maxExits {
		receive(t, h.started, "restart").end()
	}
	if len(h.failed) != 0 {
		t.Fatal(<-h.failed)
	}
}

func TestServerFailsWhenContainerdDoesNotComeBack(t *testing.T) {
	h, first := supervise(t, func(h *harness) { h.readyTimeout = 50 * time.Millisecond })
	h.silent.Store(true)
	first.end()
	next := receive(t, h.started, "restart")
	if err := receive(t, h.failed, "failure"); !errors.Is(err, ErrContainerd) {
		t.Fatal(err)
	}
	receive(t, h.done, "end")
	if !next.stopped.Load() {
		t.Fatal("the child that never answered was not stopped")
	}
}

func TestHungContainerdIsKilledAndStartedAgain(t *testing.T) {
	h, first := supervise(t, nil)
	time.Sleep(30 * time.Millisecond)
	h.silent.Store(true)
	receive(t, h.started, "restart")
	h.silent.Store(false)
	if !first.killed.Load() {
		t.Fatal("the hung child was not killed")
	}
}

// A restarted containerd that answers once and then hangs before the next
// check is killed too.
func TestContainerdThatHangsRightAfterARestartIsKilled(t *testing.T) {
	h, first := supervise(t, func(h *harness) {
		h.probe = func(context.Context) error {
			if h.silent.Swap(true) {
				return errors.New("no answer")
			}
			return nil
		}
		h.probeInterval = 20 * time.Millisecond
	})
	first.end()
	second := receive(t, h.started, "restart")
	receive(t, second.exited, "kill")
	if !second.killed.Load() {
		t.Fatal("the hung child was not killed")
	}
}

// The first start has its own limit, which is longer than hangTimeout can be.
func TestContainerdThatNeverAnsweredIsNotHung(t *testing.T) {
	h, first := supervise(t, func(h *harness) { h.silent.Store(true) })
	time.Sleep(200 * time.Millisecond)
	if first.killed.Load() || len(h.started) != 0 {
		t.Fatal("containerd was killed before its first answer")
	}
}
