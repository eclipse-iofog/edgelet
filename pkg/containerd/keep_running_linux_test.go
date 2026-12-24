//go:build linux && cgo

package containerd

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func testKeeper(restart func() error) (*keeper, chan error) {
	gaveUp := make(chan error, 1)
	return &keeper{
		restart:       restart,
		healthy:       func() bool { return true },
		kill:          func() {},
		giveUp:        func(err error) { gaveUp <- err },
		restartDelay:  time.Millisecond,
		exitWindow:    time.Minute,
		probeInterval: 5 * time.Millisecond,
		hangTimeout:   30 * time.Millisecond,
	}, gaveUp
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestKeeperRestartsAfterExit(t *testing.T) {
	var restarts atomic.Int32
	k, gaveUp := testKeeper(func() error { restarts.Add(1); return nil })
	exited, stopped := make(chan error, 1), make(chan struct{})
	defer close(stopped)
	go k.run(exited, stopped)

	exited <- errors.New("killed")
	waitFor(t, "a restart", func() bool { return restarts.Load() == 1 })
	select {
	case err := <-gaveUp:
		t.Fatalf("gave up after one exit: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
}

func TestKeeperGivesUpWhenStartKeepsFailing(t *testing.T) {
	var restarts atomic.Int32
	k, gaveUp := testKeeper(func() error { restarts.Add(1); return errors.New("no start") })
	exited, stopped := make(chan error, 1), make(chan struct{})
	defer close(stopped)
	go k.run(exited, stopped)

	exited <- errors.New("killed")
	select {
	case err := <-gaveUp:
		if !errors.Is(err, ErrContainerdKeepsFailing) {
			t.Fatalf("unexpected reason: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("expected to give up")
	}
	if got := restarts.Load(); got != keepMaxExits-1 {
		t.Fatalf("restarts = %d, want %d", got, keepMaxExits-1)
	}
}

func TestKeeperKillsHungContainerd(t *testing.T) {
	var kills atomic.Int32
	exited, stopped := make(chan error, 1), make(chan struct{})
	defer close(stopped)
	var hung atomic.Bool
	hung.Store(true)
	k, _ := testKeeper(func() error { hung.Store(false); return nil })
	k.healthy = func() bool { return !hung.Load() }
	k.kill = func() { kills.Add(1); exited <- errors.New("killed") }
	go k.run(exited, stopped)

	waitFor(t, "a healthy containerd", func() bool { return !hung.Load() })
	time.Sleep(2 * k.hangTimeout)
	if got := kills.Load(); got != 1 {
		t.Fatalf("kills = %d, want 1", got)
	}
}

func TestStopPreventsRestart(t *testing.T) {
	svc := NewService()
	svc.runFn = func() error {
		defer close(svc.done)
		svc.readyOnce.Do(func() { close(svc.ready) })
		<-svc.ctx.Done()
		return nil
	}
	if err := svc.Start(); err != nil {
		t.Fatal(err)
	}
	svc.Stop()
	if svc.resetUnlessStopped() {
		t.Fatal("a stopped service must not run again")
	}
}

func TestWatchExitsReportsAnEarlierExit(t *testing.T) {
	svc := NewService()
	svc.runFn = func() error {
		defer close(svc.done)
		svc.readyOnce.Do(func() { close(svc.ready) })
		return ErrContainerdUnexpectedExit
	}
	if err := svc.Start(); err != nil {
		t.Fatal(err)
	}
	if err := svc.Reap(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-svc.watchExits():
		if !errors.Is(err, ErrContainerdUnexpectedExit) {
			t.Fatalf("unexpected reason: %v", err)
		}
	default:
		t.Fatal("an exit before the handler was set is lost")
	}
}
