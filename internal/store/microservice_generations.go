package store

import (
	"database/sql"
	"fmt"

	"github.com/eclipse-iofog/edgelet/internal/models"
)

// The generation and rebuild generation the Controller sent with each
// microservice, kept with the list: the list reloaded at start had
// neither, so a rebuild flag saved with it -- the one a fetch set for a lost
// rebuild, already done -- could not be told from a due one and was done again
// (a delivery-generation test, 2026-10-19). A table of its own, like
// observed_generations: the store's schema version is held at 4.
const createMicroserviceGenerations = `CREATE TABLE IF NOT EXISTS microservice_generations (
	uuid               TEXT    NOT NULL PRIMARY KEY,
	generation         INTEGER NOT NULL,
	rebuild_generation INTEGER NOT NULL
)`

func saveMicroserviceGenerations(tx *sql.Tx, microservices []*models.Microservice) error {
	if _, err := tx.Exec(createMicroserviceGenerations); err != nil {
		return fmt.Errorf("create microservice generations: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM microservice_generations`); err != nil {
		return fmt.Errorf("clear microservice generations: %w", err)
	}
	for _, ms := range microservices {
		if ms == nil || ms.MicroserviceUUID == "" || (ms.Generation == 0 && ms.RebuildGeneration == 0) {
			continue
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO microservice_generations (uuid, generation, rebuild_generation) VALUES (?, ?, ?)`,
			ms.MicroserviceUUID, ms.Generation, ms.RebuildGeneration); err != nil {
			return fmt.Errorf("save generations of %s: %w", ms.MicroserviceUUID, err)
		}
	}
	return nil
}

func (d *DB) loadMicroserviceGenerations(microservices []*models.Microservice) error {
	if _, err := d.Conn().Exec(createMicroserviceGenerations); err != nil {
		return fmt.Errorf("create microservice generations: %w", err)
	}
	rows, err := d.Conn().Query(`SELECT uuid, generation, rebuild_generation FROM microservice_generations`)
	if err != nil {
		return fmt.Errorf("load microservice generations: %w", err)
	}
	defer rows.Close()
	type gens struct{ g, rg int64 }
	byUUID := map[string]gens{}
	for rows.Next() {
		var uuid string
		var g gens
		if err := rows.Scan(&uuid, &g.g, &g.rg); err != nil {
			return fmt.Errorf("scan microservice generations: %w", err)
		}
		byUUID[uuid] = g
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, ms := range microservices {
		if g, ok := byUUID[ms.MicroserviceUUID]; ok {
			ms.Generation, ms.RebuildGeneration = g.g, g.rg
		}
	}
	return nil
}
