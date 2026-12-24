package stopintent

import (
	"path/filepath"
	"testing"
)

func TestMarkers(t *testing.T) {
	t.Cleanup(SetRunDir(filepath.Join(t.TempDir(), "run")))

	if err := Clear(Drain); err != nil {
		t.Fatalf("clear without a marker: %v", err)
	}
	if err := Request(Drain); err != nil {
		t.Fatal(err)
	}
	if !Requested(Drain) || Requested(HandOver) {
		t.Fatal("only the drain marker must be set")
	}
	if err := Clear(Drain); err != nil {
		t.Fatal(err)
	}
	if Requested(Drain) {
		t.Fatal("marker still set after clear")
	}
}
