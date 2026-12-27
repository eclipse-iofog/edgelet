package backup

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const kubernetes = "v1.37.2"

// testNode has a database with one row and one file of each kind.
func testNode(t *testing.T, value string) Node {
	t.Helper()
	root := t.TempDir()
	node := Node{
		DataDir:    filepath.Join(root, "data"),
		Database:   filepath.Join(root, "data", "db", "state.db"),
		ConfigFile: filepath.Join(root, "etc", "config.yaml"),
		Registries: filepath.Join(root, "etc", "registries.yaml"),
	}
	for path, mode := range map[string]os.FileMode{
		filepath.Join(node.tls(), "ca.key"):                  0o600,
		filepath.Join(node.tls(), "ca.crt"):                  0o644,
		filepath.Join(node.cred(), "encryption-config.json"): 0o600,
		node.ConfigFile: 0o644,
		filepath.Join(node.ConfigFile+".d", "10-site.yaml"): 0o644,
		node.Registries: 0o600,
	} {
		write(t, path, value+" "+filepath.Base(path), mode)
	}
	if err := os.MkdirAll(filepath.Dir(node.Database), 0o700); err != nil {
		t.Fatal(err)
	}
	db := openWAL(t, node.Database)
	exec(t, db, "CREATE TABLE kine (value TEXT)")
	exec(t, db, "INSERT INTO kine VALUES (?)", value)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return node
}

func openWAL(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", path+"?_journal=WAL")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func exec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func values(t *testing.T, path string) string {
	t.Helper()
	rows, err := openWAL(t, path).QueryContext(t.Context(), "SELECT value FROM kine ORDER BY rowid")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var all []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatal(err)
		}
		all = append(all, value)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(all, " ")
}

func create(t *testing.T, node Node) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "node.backup")
	if err := Create(t.Context(), node, "site-1", kubernetes, file, io.Discard); err != nil {
		t.Fatal(err)
	}
	return file
}

func restoreTo(node Node, file string) Restore {
	return Restore{
		File:       file,
		Kubernetes: kubernetes,
		Place:      func(string) (Node, error) { return node, nil },
		RunDir:     filepath.Join(filepath.Dir(node.DataDir), "run"),
		StopPods:   func(context.Context) error { return nil },
		Label:      func(context.Context) {},
		Log:        io.Discard,
	}
}

// assertNode checks that every file of the node has the value.
func assertNode(t *testing.T, node Node, value string) {
	t.Helper()
	for _, path := range []string{
		filepath.Join(node.tls(), "ca.key"),
		filepath.Join(node.cred(), "encryption-config.json"),
		node.ConfigFile,
		filepath.Join(node.ConfigFile+".d", "10-site.yaml"),
		node.Registries,
	} {
		body, err := os.ReadFile(path)
		if err != nil || string(body) != value+" "+filepath.Base(path) {
			t.Fatalf("%s: %q %v", path, body, err)
		}
	}
	if got := values(t, node.Database); got != value {
		t.Fatalf("database has %q", got)
	}
	left, _ := filepath.Glob(filepath.Join(node.DataDir, "*", "*"+newSuffix))
	if _, err := os.Stat(node.record()); err == nil || len(left) > 0 {
		t.Fatalf("restore left %v and the record: %v", left, err)
	}
}

func TestBackupAndRestore(t *testing.T) {
	saved, other := testNode(t, "saved"), testNode(t, "other")
	file := create(t, saved)
	info, err := os.Stat(file)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v %v", info.Mode(), err)
	}
	if _, err := os.Stat(filepath.Join(saved.DataDir, workName)); err == nil {
		t.Fatal("the backup left its work directory")
	}
	if err := restoreTo(other, file).Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertNode(t, other, "saved")
	key, err := os.Stat(filepath.Join(other.tls(), "ca.key"))
	if err != nil || key.Mode().Perm() != 0o600 {
		t.Fatalf("key mode %v %v", key.Mode(), err)
	}
	if got := values(t, other.Database+oldSuffix); got != "other" {
		t.Fatalf("old database has %q", got)
	}
}

func TestRestoreOnNewHost(t *testing.T) {
	file := create(t, testNode(t, "saved"))
	root := t.TempDir()
	fresh := Node{
		DataDir:    filepath.Join(root, "data"),
		Database:   filepath.Join(root, "data", "db", "state.db"),
		ConfigFile: filepath.Join(root, "etc", "config.yaml"),
		Registries: filepath.Join(root, "etc", "registries.yaml"),
	}
	var log bytes.Buffer
	restore := restoreTo(fresh, file)
	restore.Log = &log
	if err := restore.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(log.String(), oldSuffix) {
		t.Fatalf("log %q", log.String())
	}
	assertNode(t, fresh, "saved")
}

// A write that is only in the write-ahead log must be in the backup, and the
// log of a killed server must not reach the restored database.
func TestWriteAheadLog(t *testing.T) {
	node := testNode(t, "saved")
	db := openWAL(t, node.Database)
	exec(t, db, "PRAGMA wal_autocheckpoint=0")
	exec(t, db, "INSERT INTO kine VALUES ('logged')")
	file := create(t, node)
	exec(t, db, "INSERT INTO kine VALUES ('later')")
	log, err := os.ReadFile(node.Database + "-wal")
	if err != nil || len(log) == 0 {
		t.Fatalf("no log: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	write(t, node.Database+"-wal", string(log), 0o600)
	if err := restoreTo(node, file).Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := values(t, node.Database); got != "saved logged" {
		t.Fatalf("database has %q", got)
	}
	if got, err := os.ReadFile(node.Database + oldSuffix + "-wal"); err != nil || !bytes.Equal(got, log) {
		t.Fatalf("the old log is not beside the old database: %v", err)
	}
}

func TestCreateRefuses(t *testing.T) {
	node := testNode(t, "saved")
	file := create(t, node)
	before, _ := os.ReadFile(file)
	if err := Create(t.Context(), node, "site-1", kubernetes, file, io.Discard); err == nil || !strings.Contains(err.Error(), "exists already") {
		t.Fatalf("got %v", err)
	}
	if after, _ := os.ReadFile(file); !bytes.Equal(before, after) {
		t.Fatal("the backup changed")
	}
	failed := filepath.Join(t.TempDir(), "failed")
	write(t, node.Database, "no database", 0o600)
	if err := Create(t.Context(), node, "site-1", kubernetes, failed, io.Discard); err == nil {
		t.Fatal("a damaged database was saved")
	}
	if _, err := os.Stat(failed); err == nil {
		t.Fatal("a failed backup left a file")
	}
	empty := Node{DataDir: t.TempDir()}
	if err := Create(t.Context(), empty, "site-1", kubernetes, failed, io.Discard); err == nil || !strings.Contains(err.Error(), "no cluster") {
		t.Fatalf("got %v", err)
	}
}

func TestRestoreRefuses(t *testing.T) {
	node := testNode(t, "other")
	file := create(t, testNode(t, "saved"))
	whole, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	flipped := bytes.Clone(whole)
	flipped[len(flipped)/2] ^= 0xff
	for name, body := range map[string][]byte{"cut": whole[:len(whole)-20], "flipped": flipped, "text": []byte("hello"), "empty": nil} {
		t.Run(name, func(t *testing.T) {
			bad := filepath.Join(t.TempDir(), name)
			write(t, bad, string(body), 0o600)
			restore := restoreTo(node, bad)
			restore.StopPods = func(context.Context) error { t.Fatal("the pods were stopped"); return nil }
			if err := restore.Run(t.Context()); !errors.Is(err, errDamaged) {
				t.Fatalf("got %v", err)
			}
		})
	}
	older := restoreTo(node, file)
	older.Kubernetes = "v1.36.9"
	if err := older.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "v1.37.2") {
		t.Fatalf("got %v", err)
	}
	running := restoreTo(node, file)
	running.StopPods = func(context.Context) error { return errors.New("the server is running") }
	if err := running.Run(t.Context()); err == nil {
		t.Fatal("restored below a running server")
	}
	assertNode(t, node, "other")
}

func TestRefusesPathsOutside(t *testing.T) {
	for _, name := range []string{"../x", "server/tls/../../x", "server/tls/..", "/etc/passwd", "server/tls/", "server/tls", "db/other", "config/config.yaml.d/a/b", ""} {
		if known(name) {
			t.Errorf("%q is accepted", name)
		}
	}
	var file bytes.Buffer
	body := fromMemory("../../evil", 0o600, []byte("x"))
	if err := writeArchive(&file, Manifest{Format: format}, []member{body}); err != nil {
		t.Fatal(err)
	}
	if _, err := readArchive(&file, func(File, io.Reader) error { t.Fatal("used"); return nil }); !errors.Is(err, errDamaged) {
		t.Fatalf("got %v", err)
	}
}

func TestNewerFormat(t *testing.T) {
	var file bytes.Buffer
	if err := writeArchive(&file, Manifest{Format: format + 1}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := readArchive(&file, nil); err == nil || !strings.Contains(err.Error(), "newer edgelet-kube") {
		t.Fatalf("got %v", err)
	}
}

func TestExternalDatabase(t *testing.T) {
	saved, other := testNode(t, "saved"), testNode(t, "other")
	database := other.Database
	saved.Database, other.Database = "", ""
	file := create(t, saved)
	if err := restoreTo(other, file).Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := values(t, database); got != "other" {
		t.Fatalf("the database has %q", got)
	}
	other.Database = database
	if err := restoreTo(other, file).Run(t.Context()); err == nil || !strings.Contains(err.Error(), "external database") {
		t.Fatalf("got %v", err)
	}
}

// A power cut can come between any two renames. Finish must then lead to the
// same end, with the old files kept.
func TestFinishAfterEveryStep(t *testing.T) {
	saved := testNode(t, "saved")
	file := create(t, saved)
	for step := 0; ; step++ {
		node := testNode(t, "other")
		restore := restoreTo(node, file)
		manifest, _, err := restore.check()
		if err != nil {
			t.Fatal(err)
		}
		moves := plan(node, manifest)
		if err := restore.prepare(t.Context(), node, moves); err != nil {
			t.Fatal(err)
		}
		if !cutAfter(t, moves, step) {
			if step < 10 {
				t.Fatalf("only %d steps", step)
			}
			return
		}
		t.Run(strconv.Itoa(step), func(t *testing.T) {
			finished, err := Finish(node.ConfigFile)
			if err != nil || !finished {
				t.Fatalf("got %v %v", finished, err)
			}
			assertNode(t, node, "saved")
			if got := values(t, node.Database+oldSuffix); got != "other" {
				t.Fatalf("old database has %q", got)
			}
			if again, err := Finish(node.ConfigFile); err != nil || again {
				t.Fatalf("second run: %v %v", again, err)
			}
		})
	}
}

// cutAfter does the first renames of a restore. It reports false when there
// are fewer.
func cutAfter(t *testing.T, moves []move, steps int) bool {
	t.Helper()
	for _, item := range moves {
		var renames [][2]string
		if there, _ := exists(item.Path); there {
			renames = append(renames, [2]string{item.Path, item.Old})
		}
		if item.Place {
			renames = append(renames, [2]string{item.Path + newSuffix, item.Path})
		}
		for _, names := range renames {
			if steps == 0 {
				return true
			}
			steps--
			if err := os.Rename(names[0], names[1]); err != nil {
				t.Fatal(err)
			}
		}
	}
	return steps == 0
}

func TestInterruptedRestoreIsFinishedFirst(t *testing.T) {
	node := testNode(t, "other")
	first := restoreTo(node, create(t, testNode(t, "first")))
	manifest, _, err := first.check()
	if err != nil {
		t.Fatal(err)
	}
	if err := first.prepare(t.Context(), node, plan(node, manifest)); err != nil {
		t.Fatal(err)
	}
	second := restoreTo(node, create(t, testNode(t, "second")))
	if err := second.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("got %v", err)
	}
	assertNode(t, node, "first")
	if err := second.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertNode(t, node, "second")
}

// A restore over a restored node keeps one old state, and no log that belongs
// to an older one.
func TestSecondRestore(t *testing.T) {
	node := testNode(t, "first")
	file := create(t, testNode(t, "saved"))
	write(t, node.Database+oldSuffix+"-wal", "stale", 0o600)
	for range 2 {
		if err := restoreTo(node, file).Run(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	assertNode(t, node, "saved")
	if got := values(t, node.Database+oldSuffix); got != "saved" {
		t.Fatalf("old database has %q", got)
	}
}

func TestManifestNamesTheNode(t *testing.T) {
	manifest, _, err := restoreTo(testNode(t, "x"), create(t, testNode(t, "y"))).check()
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Node != "site-1" || manifest.Kubernetes != kubernetes || !json.Valid([]byte(`"`+manifest.Files[0].SHA256+`"`)) {
		t.Fatalf("manifest %+v", manifest)
	}
}

// A power cut can leave copies of the database and of the keys.
func TestCleanAfterInterruption(t *testing.T) {
	node := testNode(t, "other")
	file := create(t, testNode(t, "saved"))
	left := filepath.Join(node.DataDir, workName, "state.db")
	write(t, left, "copy", 0o600)
	restore := restoreTo(node, file)
	if err := restore.unpack(t.Context(), node); err != nil {
		t.Fatal(err)
	}
	if err := Clean(node); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(left)); err == nil {
		t.Fatal("the work directory is still there")
	}
	assertNode(t, node, "other")

	write(t, left, "copy", 0o600)
	create(t, node)
	if _, err := os.Stat(filepath.Dir(left)); err == nil {
		t.Fatal("the next backup left the work directory")
	}
}

func TestCleanKeepsWhatIsNeeded(t *testing.T) {
	node := testNode(t, "other")
	restore := restoreTo(node, create(t, testNode(t, "saved")))
	manifest, _, err := restore.check()
	if err != nil {
		t.Fatal(err)
	}
	if err := restore.prepare(t.Context(), node, plan(node, manifest)); err != nil {
		t.Fatal(err)
	}
	if err := Clean(node); err != nil {
		t.Fatal(err)
	}
	if finished, err := Finish(node.ConfigFile); err != nil || !finished {
		t.Fatalf("got %v %v", finished, err)
	}
	assertNode(t, node, "saved")
}

func TestOneAtATime(t *testing.T) {
	node := testNode(t, "saved")
	file := create(t, node)
	unlock, err := lock(node.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(node.DataDir, workName)
	write(t, filepath.Join(work, "state.db"), "in use", 0o600)
	second := filepath.Join(t.TempDir(), "second")
	if err := Create(t.Context(), node, "site-1", kubernetes, second, io.Discard); !errors.Is(err, errBusy) {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(second); err == nil {
		t.Fatal("a refused backup left a file")
	}
	if err := restoreTo(node, file).Run(t.Context()); !errors.Is(err, errBusy) {
		t.Fatalf("got %v", err)
	}
	if err := Clean(node); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(work); err != nil {
		t.Fatal("the work directory of a running backup is gone")
	}
	unlock()
	if err := Create(t.Context(), node, "site-1", kubernetes, second, io.Discard); err != nil {
		t.Fatal(err)
	}
}

func TestServerAndRestoreKeepApart(t *testing.T) {
	node := testNode(t, "other")
	restore := restoreTo(node, create(t, testNode(t, "saved")))
	release, err := Hold(restore.RunDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := restore.Run(t.Context()); !errors.Is(err, errHeld) {
		t.Fatalf("while the server runs: %v", err)
	}
	assertNode(t, node, "other")
	release()
	restore.StopPods = func(context.Context) error {
		if _, err := Hold(restore.RunDir); !errors.Is(err, errHeld) {
			t.Errorf("a server can start during a restore: %v", err)
		}
		return nil
	}
	if err := restore.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertNode(t, node, "saved")
}

// The next start has the old settings, which name the old data directory.
func TestFinishWithAnotherDataDirectory(t *testing.T) {
	old := testNode(t, "other")
	node := old
	node.DataDir = filepath.Join(t.TempDir(), "data")
	node.Database = filepath.Join(node.DataDir, "db", "state.db")
	restore := restoreTo(node, create(t, testNode(t, "saved")))
	manifest, _, err := restore.check()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(node.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := restore.prepare(t.Context(), node, plan(node, manifest)); err != nil {
		t.Fatal(err)
	}
	if err := Clean(old); err != nil {
		t.Fatal(err)
	}
	if finished, err := Finish(old.ConfigFile); err != nil || !finished {
		t.Fatalf("got %v %v", finished, err)
	}
	assertNode(t, node, "saved")
}

func TestNoBackupOfHalfARestore(t *testing.T) {
	node := testNode(t, "other")
	restore := restoreTo(node, create(t, testNode(t, "saved")))
	manifest, _, err := restore.check()
	if err != nil {
		t.Fatal(err)
	}
	if err := restore.prepare(t.Context(), node, plan(node, manifest)); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "second")
	if err := Create(t.Context(), node, "site-1", kubernetes, file, io.Discard); err == nil || !strings.Contains(err.Error(), "was interrupted") {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(file); err == nil {
		t.Fatal("a refused backup left a file")
	}
}

func TestRollbackJournal(t *testing.T) {
	node := testNode(t, "other")
	file := create(t, testNode(t, "saved"))
	write(t, node.Database+"-journal", "old", 0o600)
	if err := restoreTo(node, file).Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(node.Database + "-journal"); err == nil {
		t.Fatal("the old journal is beside the new database")
	}
	if _, err := os.Stat(node.Database + oldSuffix + "-journal"); err != nil {
		t.Fatal(err)
	}
}

// The server can't start before the labels are set, because restore still holds
// the lock.
func TestRestoreLabelsWhatItRestored(t *testing.T) {
	saved, other := testNode(t, "saved"), testNode(t, "other")
	restore := restoreTo(other, create(t, saved))
	calls := 0
	restore.Label = func(context.Context) {
		calls++
		assertNode(t, other, "saved")
		if _, err := Hold(restore.RunDir); !errors.Is(err, errHeld) {
			t.Errorf("the server can start: %v", err)
		}
	}
	if err := restore.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("%d calls", calls)
	}
}
