package store

import (
	"database/sql"
	"path/filepath"
	"reflect"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/eclipse-iofog/edgelet/internal/models"
)

func routerServiceAccount() *models.ServiceAccount {
	return &models.ServiceAccount{
		Name:    "router",
		RoleRef: models.ServiceAccountRoleRef{Kind: "Role", Name: "router"},
		Rules: []models.ServiceAccountRule{{
			APIGroups:     []string{"edgelet.iofog.org/v1"},
			Resources:     []string{"microservices/config/self"},
			Verbs:         []string{"get"},
			ResourceNames: []string{"router"},
		}},
	}
}

func loadOneServiceAccount(t *testing.T, db *DB, uuid string) *models.ServiceAccount {
	t.Helper()
	loaded, err := db.LoadControllerMicroservices()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	for _, ms := range loaded {
		if ms.MicroserviceUUID == uuid {
			return ms.ServiceAccount
		}
	}
	t.Fatalf("microservice %s not found", uuid)
	return nil
}

func TestControllerMicroserviceServiceAccountFollowsLastSave(t *testing.T) {
	db := openFreshStoreDB(t)

	ms := models.NewMicroservice("ms-1", "router:latest")
	other := models.NewMicroservice("ms-2", "app:latest")
	save := func() {
		t.Helper()
		if err := db.SaveControllerMicroservices([]*models.Microservice{ms, other}); err != nil {
			t.Fatalf("save: %v", err)
		}
	}

	ms.ServiceAccount = routerServiceAccount()
	save()
	if got := loadOneServiceAccount(t, db, "ms-1"); !reflect.DeepEqual(got, routerServiceAccount()) {
		t.Fatalf("service account = %+v", got)
	}
	if got := loadOneServiceAccount(t, db, "ms-2"); got == nil || len(got.Rules) != 0 {
		t.Fatalf("microservice without service account got %+v", got)
	}

	// Rules that the Controller takes away must not come back from the store.
	ms.ServiceAccount.Rules = nil
	save()
	if got := loadOneServiceAccount(t, db, "ms-1"); got == nil || len(got.Rules) != 0 {
		t.Fatalf("removed rules are still stored: %+v", got)
	}
	ms.ServiceAccount = nil
	save()
	if got := loadOneServiceAccount(t, db, "ms-1"); got == nil || len(got.Rules) != 0 {
		t.Fatalf("removed service account is still stored: %+v", got)
	}
}

func TestDecodeServiceAccountGrantsNothingOnDamagedValue(t *testing.T) {
	for _, raw := range []string{"", "null", "{", `{"name":"a","rules":[{"apiGroups":["g"],"verbs":["get"]},{"verbs":5}]}`,
		`{"name":"a","rules":[{"apiGroups":["g"],"resources":["r"],"verbs":["get"],"resourceNamez":["a"]}]}`, `{"name":"a"}{`} {
		if got := decodeServiceAccount(&raw); got != nil {
			t.Fatalf("decodeServiceAccount(%q) = %+v, want nil", raw, got)
		}
	}
	if got := decodeServiceAccount(nil); got != nil {
		t.Fatalf("decodeServiceAccount(nil) = %+v, want nil", got)
	}
}

func TestSchemaV4DatabaseGainsServiceAccount(t *testing.T) {
	dir := t.TempDir()
	writeStoreFixtureThrough(t, dir, 4)
	raw, err := sql.Open("sqlite", filepath.Join(dir, dbFileName))
	if err != nil {
		t.Fatalf("open fixture: %v", err)
	}
	if _, err := raw.Exec(`INSERT INTO controller_microservices (uuid, image_name) VALUES ('ms-old', 'router:latest')`); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close fixture: %v", err)
	}

	db := openStoreAt(t, dir)
	if got := loadOneServiceAccount(t, db, "ms-old"); got != nil {
		t.Fatalf("row from an older version got a service account: %+v", got)
	}
}

// A commit must be on disk when the call returns: a node that loses power right
// after provisioning must keep its private key.
func TestStoreSyncsEveryCommit(t *testing.T) {
	db := openStoreAt(t, t.TempDir())
	var journal string
	if err := db.Conn().QueryRow("PRAGMA journal_mode").Scan(&journal); err != nil {
		t.Fatal(err)
	}
	var synchronous int
	if err := db.Conn().QueryRow("PRAGMA synchronous").Scan(&synchronous); err != nil {
		t.Fatal(err)
	}
	if journal != "wal" || synchronous != 2 {
		t.Fatalf("journal_mode=%s synchronous=%d, want wal and 2 (FULL)", journal, synchronous)
	}
}
