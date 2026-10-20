package edgeletapi

import (
	"net"
	"testing"
	"time"
)

// A port held for a moment is waited for, not given up on at once.
func TestListenTCPWithRetry_WaitsForAPortInUse(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := held.Addr().String()
	go func() { time.Sleep(700 * time.Millisecond); _ = held.Close() }()

	l, err := listenTCPWithRetry(addr, 5*time.Second)
	if err != nil {
		t.Fatalf("the port came free after 0.7 s, but listening failed: %v", err)
	}
	_ = l.Close()
}

// A port that stays in use fails once the window is over.
func TestListenTCPWithRetry_GivesUpAfterTheWindow(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	start := time.Now()
	if _, err := listenTCPWithRetry(held.Addr().String(), time.Second); err == nil {
		t.Fatal("listening on a port held throughout succeeded")
	}
	if time.Since(start) < time.Second {
		t.Error("gave up before the window was over")
	}
}
