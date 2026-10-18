package observedgen

import "testing"

type memStore struct {
	values map[string]int64
	saves  int
}

func (m *memStore) LoadObservedGenerations() (map[string]int64, error) {
	out := map[string]int64{}
	for k, v := range m.values {
		out[k] = v
	}
	return out, nil
}

func (m *memStore) SaveObservedGeneration(uuid string, generation int64) error {
	m.values[uuid] = generation
	m.saves++
	return nil
}

func TestStampOnlyMovesForwardAndPersists(t *testing.T) {
	m := &memStore{values: map[string]int64{"a": 3}}
	SetStore(m)
	if g, ok := Get("a"); !ok || g != 3 {
		t.Fatalf("loaded a = %d %v, want 3 true", g, ok)
	}
	if _, ok := Get("b"); ok {
		t.Fatal("b was never observed")
	}
	Stamp("a", 2)
	Stamp("a", 0)
	Stamp("", 9)
	if g, _ := Get("a"); g != 3 || m.saves != 0 {
		t.Fatalf("a = %d after older stamps, %d saves; want 3, 0", g, m.saves)
	}
	Stamp("a", 5)
	Stamp("b", 1)
	if g, _ := Get("a"); g != 5 || m.values["a"] != 5 || m.values["b"] != 1 || m.saves != 2 {
		t.Fatalf("a = %d, store %v, %d saves", g, m.values, m.saves)
	}
	// A restart reads them back.
	SetStore(m)
	if g, ok := Get("b"); !ok || g != 1 {
		t.Fatalf("after reload b = %d %v", g, ok)
	}
	if s := Snapshot(); len(s) != 2 || s["a"] != 5 {
		t.Fatalf("snapshot %v", s)
	}
}
