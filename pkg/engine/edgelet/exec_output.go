//go:build linux

package edgelet

import (
	"io"
	"sync"
	"time"
)

// execOutputIdleTimeout is how long the output of an ended exec process may stay
// silent before its session ends. The output closes at once unless a process that
// the command left in the container still holds it.
const execOutputIdleTimeout = 2 * time.Second

// execOutputMaxIdles limits the wait for a left process that keeps writing, as a
// multiple of the idle timeout. Time spent on a slow reader doesn't count.
const execOutputMaxIdles = 5

// execOutput tracks the copy of the output of an exec process to the caller.
type execOutput struct {
	mu      sync.Mutex
	writing int
	last    time.Time
}

func (o *execOutput) writer(w io.Writer) io.Writer {
	if w == nil {
		return nil
	}
	return &execOutputWriter{w: w, out: o}
}

type execOutputWriter struct {
	w   io.Writer
	out *execOutput
}

func (w *execOutputWriter) Write(p []byte) (int, error) {
	w.out.mu.Lock()
	w.out.writing++
	w.out.mu.Unlock()
	n, err := w.w.Write(p)
	w.out.mu.Lock()
	w.out.writing--
	w.out.last = time.Now()
	w.out.mu.Unlock()
	return n, err
}

// idleSince returns for how long nothing was written since start, and whether a
// write waits for the reader.
func (o *execOutput) idleSince(start time.Time) (idle time.Duration, blocked bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.writing > 0 {
		return 0, true
	}
	if o.last.After(start) {
		start = o.last
	}
	return time.Since(start), false
}

// drain waits until wait returns, which is when the output has ended. It gives up
// and returns false when nothing arrives for idle, or when the output still goes on
// after execOutputMaxIdles times idle. A reader that is slow to take the output
// doesn't count for either.
func (o *execOutput) drain(wait func(), idle time.Duration) bool {
	done := make(chan struct{})
	go func() {
		wait()
		close(done)
	}()
	start := time.Now()
	tick := idle / 10
	var waited time.Duration
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return true
		case <-ticker.C:
			silent, blocked := o.idleSince(start)
			if !blocked {
				waited += tick
			}
			if silent >= idle || waited >= execOutputMaxIdles*idle {
				return false
			}
		}
	}
}

// eofNotifyReader calls onEOF once when r ends.
type eofNotifyReader struct {
	r     io.Reader
	once  sync.Once
	onEOF func()
}

func (r *eofNotifyReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if err != nil {
		r.once.Do(r.onEOF)
	}
	return n, err
}
