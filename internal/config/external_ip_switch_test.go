package config

import (
	"sync/atomic"
	"testing"
	"time"
)

// With EDGELET_EXTERNAL_IP_LOOKUP=off no lookup is made at all.
func TestExternalIPLookupSwitchedOff(t *testing.T) {
	var calls int32
	saved := runExternalIPRefresh
	runExternalIPRefresh = func() { atomic.AddInt32(&calls, 1) }
	defer func() { runExternalIPRefresh = saved }()

	t.Setenv(ExternalIPLookupEnv, "off")
	ScheduleIPAddressExternalRefresh()
	time.Sleep(50 * time.Millisecond)
	if n := atomic.LoadInt32(&calls); n != 0 {
		t.Fatalf("lookup ran %d time(s) with %s=off", n, ExternalIPLookupEnv)
	}

	t.Setenv(ExternalIPLookupEnv, "")
	ScheduleIPAddressExternalRefresh()
	for i := 0; i < 50 && atomic.LoadInt32(&calls) == 0; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Fatalf("lookup ran %d time(s) by default, want 1", n)
	}
}
