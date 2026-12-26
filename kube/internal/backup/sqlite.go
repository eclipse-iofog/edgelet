package backup

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"

	_ "github.com/mattn/go-sqlite3" // the driver that kine uses
)

// snapshot writes a whole copy of the database at from to a new file. The
// server can keep writing. A plain copy of the file would miss what is still
// in the write-ahead log.
func snapshot(ctx context.Context, from, to string) error {
	db, err := openDatabase(from, "rw")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", to); err != nil {
		return fmt.Errorf("copy the database %s: %w", from, err)
	}
	return checkDatabase(ctx, to)
}

// checkDatabase reports a damaged database file.
func checkDatabase(ctx context.Context, path string) error {
	db, err := openDatabase(path, "ro")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	var result string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check(1)").Scan(&result); err != nil {
		return fmt.Errorf("check the database: %w", err)
	}
	if result != "ok" {
		return fmt.Errorf("the database is damaged: %s", result)
	}
	return nil
}

func openDatabase(path, mode string) (*sql.DB, error) {
	dsn := (&url.URL{Scheme: "file", OmitHost: true, Path: path, RawQuery: "_busy_timeout=30000&mode=" + mode}).String()
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, fmt.Errorf("open the database %s: %w", path, err)
	}
	return db, nil
}
