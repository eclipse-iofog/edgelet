package store

import "testing"

func TestObservedGenerationsRoundTrip(t *testing.T) {
	d := &DB{}
	if err := d.Open(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if got, err := d.LoadObservedGenerations(); err != nil || len(got) != 0 {
		t.Fatalf("empty store: %v %v", got, err)
	}
	if err := d.SaveObservedGeneration("a", 2); err != nil {
		t.Fatal(err)
	}
	if err := d.SaveObservedGeneration("a", 3); err != nil {
		t.Fatal(err)
	}
	got, err := d.LoadObservedGenerations()
	if err != nil || got["a"] != 3 || len(got) != 1 {
		t.Fatalf("got %v %v", got, err)
	}
}
