//go:build linux

package edgelet

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestExecOutputDrainWaitsForLateOutput(t *testing.T) {
	out := &execOutput{}
	var got bytes.Buffer
	w := out.writer(&got)
	// Each pause is shorter than the idle limit, all of them together are longer.
	drained := out.drain(func() {
		for range 6 {
			time.Sleep(40 * time.Millisecond)
			_, _ = io.WriteString(w, "x")
		}
	}, 150*time.Millisecond)
	if !drained || got.String() != "xxxxxx" {
		t.Fatalf("drained=%v output=%q", drained, got.String())
	}
}

func TestExecOutputDrainWaitsForSlowReader(t *testing.T) {
	out := &execOutput{}
	pr, pw := io.Pipe()
	w := out.writer(pw)
	read := make(chan string, 1)
	go func() {
		time.Sleep(300 * time.Millisecond)
		buf := make([]byte, 16)
		n, _ := pr.Read(buf)
		read <- string(buf[:n])
	}()
	if !out.drain(func() { _, _ = io.WriteString(w, "last line") }, 100*time.Millisecond) {
		t.Fatal("drain gave up while the reader was slow")
	}
	if got := <-read; got != "last line" {
		t.Fatalf("read %q", got)
	}
}

func TestExecOutputDrainGivesUpOnSilence(t *testing.T) {
	out := &execOutput{}
	release := make(chan struct{})
	defer close(release)
	if out.drain(func() { <-release }, 50*time.Millisecond) {
		t.Fatal("drain reported the end of an output that stayed open")
	}
}

func TestExecOutputDrainGivesUpOnEndlessOutput(t *testing.T) {
	out := &execOutput{}
	w := out.writer(io.Discard)
	stop := make(chan struct{})
	defer close(stop)
	drained := out.drain(func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
				_, _ = io.WriteString(w, "x")
			}
		}
	}, 50*time.Millisecond)
	if drained {
		t.Fatal("drain reported the end of an output that goes on")
	}
}

func TestExecOutputWriterKeepsNil(t *testing.T) {
	if w := (&execOutput{}).writer(nil); w != nil {
		t.Fatalf("writer of nil = %v, want nil", w)
	}
}

func TestEOFNotifyReader(t *testing.T) {
	calls := 0
	r := &eofNotifyReader{r: strings.NewReader("input"), onEOF: func() { calls++ }}
	buf := make([]byte, 16)
	if n, err := r.Read(buf); err != nil || string(buf[:n]) != "input" || calls != 0 {
		t.Fatalf("first read %q err=%v calls=%d", buf[:n], err, calls)
	}
	for range 2 {
		if _, err := r.Read(buf); !errors.Is(err, io.EOF) {
			t.Fatalf("err=%v, want EOF", err)
		}
	}
	if calls != 1 {
		t.Fatalf("onEOF ran %d times, want 1", calls)
	}
}
