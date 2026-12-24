//go:build linux && cgo

package containerd

import (
	"errors"
	"fmt"
	"syscall"
	"time"
)

// ErrContainerdKeepsFailing is the reason KeepRunning gives up.
var ErrContainerdKeepsFailing = errors.New("containerd keeps failing")

const (
	// keepRestartDelay is the time between an exit of containerd and its restart.
	keepRestartDelay = time.Second
	// keepMaxExits is the number of exits within keepExitWindow that ends the attempts.
	keepMaxExits   = 5
	keepExitWindow = 5 * time.Minute
	// keepProbeInterval is the time between two checks that containerd answers.
	keepProbeInterval = 10 * time.Second
	// keepHangTimeout is how long containerd can go without an answer.
	keepHangTimeout = 2 * time.Minute
)

// keeper starts containerd again when it exits, and kills it when it hangs.
type keeper struct {
	// restart readies the host and starts containerd. It returns errStopped
	// after Stop.
	restart func() error
	healthy func() bool
	kill    func()
	giveUp  func(error)

	restartDelay, exitWindow, probeInterval, hangTimeout time.Duration
}

var errStopped = errors.New("containerd was stopped")

// KeepRunning starts containerd again when it exits unexpectedly or gives no
// answer for keepHangTimeout. Containers keep running meanwhile. giveUp is
// called once when containerd can't be kept running. Call it after Start; it
// ends with Stop.
func (s *Service) KeepRunning(giveUp func(error)) {
	k := &keeper{
		restart: s.restartInPlace,
		healthy: s.IsHealthy,
		kill: func() {
			if err := s.signalProcess(syscall.SIGKILL); err != nil {
				logger.Warnf("Failed to kill containerd: %v", err)
			}
		},
		giveUp:        giveUp,
		restartDelay:  keepRestartDelay,
		exitWindow:    keepExitWindow,
		probeInterval: keepProbeInterval,
		hangTimeout:   keepHangTimeout,
	}
	go k.run(s.watchExits(), s.stopped)
}

// watchExits returns a channel that gets the unexpected exits of containerd,
// including one between Start and this call, when no handler was set.
func (s *Service) watchExits() <-chan error {
	exited := make(chan error, 1)
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.done:
		exited <- ErrContainerdUnexpectedExit
	default:
	}
	s.unexpectedExitHandler = func(err error) { exited <- err }
	return exited
}

func (k *keeper) run(exited <-chan error, stopped <-chan struct{}) {
	ticker := time.NewTicker(k.probeInterval)
	defer ticker.Stop()
	var exits []time.Time
	answered := time.Now()
	for {
		select {
		case <-stopped:
			return
		case <-ticker.C:
			if k.healthy() {
				answered = time.Now()
			} else if time.Since(answered) >= k.hangTimeout {
				logger.Errorf("Containerd gave no answer for %s; killing it", k.hangTimeout)
				k.kill()
				answered = time.Now()
			}
			continue
		case err := <-exited:
			logger.Errorf("Containerd exited: %v", err)
		}
		// A failed start counts as an exit too.
		for {
			now := time.Now()
			recent := exits[:0]
			for _, at := range exits {
				if now.Sub(at) < k.exitWindow {
					recent = append(recent, at)
				}
			}
			exits = append(recent, now)
			if len(exits) >= keepMaxExits {
				k.giveUp(fmt.Errorf("%w: %d exits in %s", ErrContainerdKeepsFailing, len(exits), k.exitWindow))
				return
			}
			select {
			case <-stopped:
				return
			case <-time.After(k.restartDelay):
			}
			err := k.restart()
			if errors.Is(err, errStopped) {
				return
			}
			if err == nil {
				logger.Info("Containerd is running again")
				break
			}
			logger.Errorf("Containerd did not start again: %v", err)
		}
		answered = time.Now()
	}
}

// restartInPlace starts containerd again in the same service.
func (s *Service) restartInPlace() error {
	// The exit is reported just before the run loop ends.
	if err := s.Reap(); err != nil {
		return err
	}
	PrepareEmbeddedContainerdBootstrap()
	if !s.resetUnlessStopped() {
		return errStopped
	}
	return s.Start()
}
