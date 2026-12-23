package edgeguard

import (
	"testing"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/config"
	"github.com/eclipse-iofog/edgelet/internal/fieldagent"
	"github.com/eclipse-iofog/edgelet/internal/store"
)

func TestHardwareChangeBaselineWhenDeprovisionFails(t *testing.T) {
	for name, tc := range map[string]struct {
		uuid string
		keep bool
	}{
		"still provisioned":     {uuid: "agent-1", keep: true},
		"no longer provisioned": {uuid: "", keep: false},
	} {
		t.Run(name, func(t *testing.T) { testHardwareChangeBaseline(t, tc.uuid, tc.keep) })
	}
}

func testHardwareChangeBaseline(t *testing.T, uuid string, keep bool) {
	cfg := config.GetInstance()
	previous := cfg.IOFogUUID
	cfg.IOFogUUID = uuid
	t.Cleanup(func() { cfg.IOFogUUID = previous })

	db := store.GetInstance()
	_ = db.Close()
	if err := db.Open(t.TempDir()); err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.UpsertEdgeGuardSignature("baseline"); err != nil {
		t.Fatal(err)
	}

	// A running provision or deprovision makes the deprovision fail.
	release := fieldagent.HoldProvisioningForTest(time.Millisecond)
	defer release()
	GetInstance().handleHardwareChange()

	if got, found, err := db.GetEdgeGuardSignature(); err != nil || found != keep {
		t.Fatalf("signature = %q, found %v, err %v; want kept = %v", got, found, err, keep)
	}
}
