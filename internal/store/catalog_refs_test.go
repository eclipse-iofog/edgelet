package store

import "testing"

func TestReplaceRefs_WritesOnlyChanges(t *testing.T) {
	db := openFreshStoreDB(t)
	for _, tc := range []struct {
		table   string
		replace func(string, []string) error
	}{
		{"model_refs", db.ReplaceWorkloadModelRefs},
		{"knowledge_refs", db.ReplaceKnowledgeRefs},
	} {
		t.Run(tc.table, func(t *testing.T) {
			for _, stmt := range []string{
				"CREATE TABLE log_" + tc.table + " (n INTEGER)",
				"CREATE TRIGGER ins_" + tc.table + " AFTER INSERT ON " + tc.table + " BEGIN INSERT INTO log_" + tc.table + " VALUES (1); END",
				"CREATE TRIGGER del_" + tc.table + " AFTER DELETE ON " + tc.table + " BEGIN INSERT INTO log_" + tc.table + " VALUES (1); END",
			} {
				if _, err := db.Conn().Exec(stmt); err != nil {
					t.Fatal(err)
				}
			}
			steps := []struct {
				names  []string
				rows   int
				writes bool
			}{
				{[]string{"a", "b"}, 2, true},
				{[]string{"b", " a ", "b", ""}, 2, false},
				{[]string{"a"}, 1, true},
				{[]string{"c"}, 1, true},
				{nil, 0, true},
				{nil, 0, false},
			}
			for i, step := range steps {
				before := countRows(t, db, "log_"+tc.table)
				if err := tc.replace("ms-1", step.names); err != nil {
					t.Fatalf("step %d: %v", i, err)
				}
				if got := countRows(t, db, "log_"+tc.table) != before; got != step.writes {
					t.Fatalf("step %d: wrote=%v, want %v", i, got, step.writes)
				}
				if got := countRows(t, db, tc.table); got != step.rows {
					t.Fatalf("step %d: %d rows, want %d", i, got, step.rows)
				}
			}
		})
	}
}

func countRows(t *testing.T, db *DB, table string) int {
	t.Helper()
	var n int
	if err := db.Conn().QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
