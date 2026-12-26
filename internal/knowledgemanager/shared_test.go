package knowledgemanager

import (
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/store"
)

func TestShared_PruneSeesPullOfAnotherCaller(t *testing.T) {
	base, puller, hub := newTestManager(t)
	root := t.TempDir()
	m := Shared(base.db, root)
	m.SetPullers(puller, hub)
	if _, err := m.UpsertDesired(sampleKnowledge("busy", "ai/busy", "latest", 1, nil)); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	puller.block = make(chan struct{})
	op, err := m.StartPull("busy")
	if err != nil {
		t.Fatalf("start pull: %v", err)
	}
	if _, err := Shared(base.db, root+" ").PruneDangling(); err != nil {
		t.Fatalf("prune: %v", err)
	}
	if _, err := m.db.GetLocalKnowledge("busy"); err != nil {
		t.Fatalf("prune removed an item that is being pulled: %v", err)
	}
	close(puller.block)
	waitOp(t, m, op.OperationID)
}

func TestShared_OnePerRoot(t *testing.T) {
	db := store.GetInstance()
	root := t.TempDir()
	first, second := Shared(db, root), Shared(db, root)
	if first != second {
		t.Fatal("the same root must give the same manager")
	}
	if Shared(db, root) == Shared(db, t.TempDir()) {
		t.Fatal("another root must give another manager")
	}
}

func TestReleaseName_KeepsNewerPull(t *testing.T) {
	m, _, _ := newTestManager(t)
	m.active["m"] = "second"
	m.releaseName("m", "first")
	if !m.hasActivePull("m") {
		t.Fatal("the end of an older pull must not end the newer one")
	}
	m.releaseName("m", "second")
	if m.hasActivePull("m") {
		t.Fatal("the pull has ended")
	}
}
