package store

import (
	"errors"
	"fmt"
)

// The table is created here, not by a migration: the store's schema version is
// held at 4 upstream (schema_v4_test.go), and a lab table must not move it.
const createObservedGenerations = `CREATE TABLE IF NOT EXISTS observed_generations (
	uuid       TEXT    NOT NULL PRIMARY KEY,
	generation INTEGER NOT NULL
)`

// LoadObservedGenerations returns the generation each Controller microservice
// last converged at.
func (d *DB) LoadObservedGenerations() (map[string]int64, error) {
	if d.Conn() == nil {
		return nil, errors.New("sqlite not open")
	}
	if _, err := d.Conn().Exec(createObservedGenerations); err != nil {
		return nil, fmt.Errorf("create observed generations: %w", err)
	}
	rows, err := d.Conn().Query(`SELECT uuid, generation FROM observed_generations`)
	if err != nil {
		return nil, fmt.Errorf("load observed generations: %w", err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var uuid string
		var generation int64
		if err := rows.Scan(&uuid, &generation); err != nil {
			return nil, fmt.Errorf("scan observed generation: %w", err)
		}
		out[uuid] = generation
	}
	return out, rows.Err()
}

// SaveObservedGeneration records the generation a microservice converged at.
func (d *DB) SaveObservedGeneration(uuid string, generation int64) error {
	if d.Conn() == nil {
		return errors.New("sqlite not open")
	}
	if _, err := d.Conn().Exec(createObservedGenerations); err != nil {
		return fmt.Errorf("create observed generations: %w", err)
	}
	if _, err := d.Conn().Exec(
		`INSERT INTO observed_generations (uuid, generation) VALUES (?, ?)
		 ON CONFLICT(uuid) DO UPDATE SET generation = excluded.generation`,
		uuid, generation,
	); err != nil {
		return fmt.Errorf("save observed generation: %w", err)
	}
	return nil
}
