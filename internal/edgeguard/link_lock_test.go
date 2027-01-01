package edgeguard

import "testing"

func TestBrokenLinkLocks(t *testing.T) {
	for _, tt := range []struct {
		locked, live string
		broken       bool
	}{
		{"1", "0", false},
		{"1", "unknown", false},
		{"1", "1", false},
		{"0", "unknown", false},
		{"unknown", "0", false},
		{"0", "1", true},
		{"unknown", "1", true},
		{"", "1", true},
		{linkWireless, linkWireless, false},
	} {
		locked := []NICIdentity{{Name: "eth0", MAC: "aa:bb:cc:dd:ee:ff", LinkState: tt.locked}}
		live := []NICIdentity{{Name: "eth0", MAC: "AA:BB:CC:DD:EE:FF", LinkState: tt.live}}
		if got := len(brokenLinkLocks(locked, live)) > 0; got != tt.broken {
			t.Errorf("%q -> %q broken = %v, want %v", tt.locked, tt.live, got, tt.broken)
		}
	}
}

func TestDownwardLinkLogOncePerTransition(t *testing.T) {
	locked := []NICIdentity{{Name: "eth0", MAC: "aa:bb:cc:dd:ee:ff", LinkState: "1"}}
	liveDown := []NICIdentity{{Name: "eth0", MAC: "aa:bb:cc:dd:ee:ff", LinkState: "0"}}
	liveUp := []NICIdentity{{Name: "eth0", MAC: "aa:bb:cc:dd:ee:ff", LinkState: "1"}}

	first, observed := applyDownwardObservations(nil, locked, liveDown)
	if len(first) != 1 {
		t.Fatalf("first downward notices = %d, want 1", len(first))
	}
	second, observed := applyDownwardObservations(observed, locked, liveDown)
	if len(second) != 0 {
		t.Fatalf("repeated downward notices = %d, want 0", len(second))
	}
	_, observed = applyDownwardObservations(observed, locked, liveUp)
	third, _ := applyDownwardObservations(observed, locked, liveDown)
	if len(third) != 1 {
		t.Fatalf("downward after recovery notices = %d, want 1", len(third))
	}
}
