package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/controlplane"
	"github.com/eclipse-iofog/edgelet/internal/models"
)

const controlPlaneSingletonID = 1

// UpsertSystemControlPlane stores the whole singleton system control plane row, for a new
// control plane. In a row that is there, it leaves ControllerRegistered and
// InitialRebuildSkipped as they are. To change a row that was read before, use
// UpdateSystemControlPlaneStatus or ChangeSystemControlPlaneManifest: they keep what
// another writer changed in the meantime.
func (d *DB) UpsertSystemControlPlane(dep *models.ControlPlaneDeployment) error {
	_, err := d.writeSystemControlPlane(dep, false)
	return err
}

// DeploySystemControlPlane stores a new manifest, which the Controller does not know yet,
// when the same control plane is still there. It returns found=false when the row is gone.
func (d *DB) DeploySystemControlPlane(dep *models.ControlPlaneDeployment) (found bool, err error) {
	dep.ControllerRegistered = false
	return d.writeSystemControlPlane(dep, true)
}

// UpdateSystemControlPlaneStatus stores what was observed of the controller container. It
// leaves the manifest, the generation, the desired state and the registration as they are,
// because they can have changed since dep was read. The image is stored only for the
// generation of dep. It returns found=false when the control plane is gone.
func (d *DB) UpdateSystemControlPlaneStatus(dep *models.ControlPlaneDeployment) (found bool, err error) {
	if dep == nil {
		return false, errors.New("control plane deployment is nil")
	}
	dep.NormalizeDefaults()
	found, err = d.updateControlPlaneRow(`UPDATE system_control_plane SET
		image = CASE WHEN generation = ? THEN ? ELSE image END,
		container_id = ?, state = ?, runtime_state = ?, last_error = ?, restart_count = ?,
		last_transition_at = ?, last_reconcile_at = ?, last_start_attempt_at = ?,
		failure_count = ?, deleted_at = ?, observed_generation = ?, updated_at = ?
		WHERE controller_uuid = ?`,
		dep.Generation, dep.Image,
		dep.ContainerID, dep.State, dep.RuntimeState, dep.LastError, dep.RestartCount,
		dep.LastTransitionAt, dep.LastReconcileAt, dep.LastStartAttemptAt,
		dep.FailureCount, dep.DeletedAt, dep.ObservedGeneration, time.Now().Unix(),
		dep.ControllerUUID)
	if err != nil || !found {
		return false, err
	}
	return true, d.upsertControlPlanePersistentVolumes(dep.ControllerUUID)
}

// ChangeSystemControlPlaneManifest stores a changed manifest and image as the next
// generation of the control plane that was read as before. It returns changed=false when
// the row has another manifest or generation by now, or is gone. The caller then has to
// read it again.
func (d *DB) ChangeSystemControlPlaneManifest(before *models.ControlPlaneDeployment, manifestYAML, image string) (changed bool, err error) {
	if before == nil {
		return false, errors.New("control plane deployment is nil")
	}
	return d.updateControlPlaneRow(`UPDATE system_control_plane SET
		manifest_yaml = ?, image = ?, generation = generation + 1, updated_at = ?
		WHERE controller_uuid = ? AND generation = ? AND manifest_yaml = ?`,
		manifestYAML, image, time.Now().Unix(),
		before.ControllerUUID, before.Generation, before.ManifestYAML)
}

func (d *DB) writeSystemControlPlane(dep *models.ControlPlaneDeployment, deploy bool) (bool, error) {
	if dep == nil {
		return false, errors.New("control plane deployment is nil")
	}
	if strings.TrimSpace(dep.ControllerUUID) == "" {
		return false, errors.New("controller_uuid is required")
	}
	if strings.TrimSpace(dep.ManifestYAML) == "" {
		return false, errors.New("manifest_yaml is required")
	}
	if strings.TrimSpace(dep.Name) == "" {
		return false, errors.New("name is required")
	}
	if d.Conn() == nil {
		return false, errors.New("database is closed")
	}

	dep.NormalizeDefaults()

	controllerRegistered := boolToSQLiteInt(dep.ControllerRegistered)
	initialRebuildSkipped := boolToSQLiteInt(dep.InitialRebuildSkipped)

	res, err := d.Conn().Exec(`INSERT INTO system_control_plane (
		id, controller_uuid, namespace, name, manifest_yaml, image, container_id,
		state, desired_state, runtime_state, last_error, restart_count,
		last_transition_at, last_reconcile_at, last_start_attempt_at, failure_count,
		deleted_at, generation, observed_generation, controller_registered,
		initial_rebuild_skipped, created_at, updated_at
	) SELECT
		?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,strftime('%s','now'),?
	WHERE ? = 0 OR EXISTS (SELECT 1 FROM system_control_plane WHERE id = ? AND controller_uuid = ?)
	ON CONFLICT(id) DO UPDATE SET
		controller_uuid=excluded.controller_uuid,
		namespace=excluded.namespace,
		name=excluded.name,
		manifest_yaml=excluded.manifest_yaml,
		image=excluded.image,
		container_id=excluded.container_id,
		state=excluded.state,
		desired_state=excluded.desired_state,
		runtime_state=excluded.runtime_state,
		last_error=excluded.last_error,
		restart_count=excluded.restart_count,
		last_transition_at=excluded.last_transition_at,
		last_reconcile_at=excluded.last_reconcile_at,
		last_start_attempt_at=excluded.last_start_attempt_at,
		failure_count=excluded.failure_count,
		deleted_at=excluded.deleted_at,
		generation=excluded.generation,
		observed_generation=excluded.observed_generation,
		controller_registered=CASE WHEN ? THEN 0 ELSE system_control_plane.controller_registered END,
		updated_at=excluded.updated_at`,
		controlPlaneSingletonID,
		dep.ControllerUUID, dep.Namespace, dep.Name, dep.ManifestYAML, dep.Image, dep.ContainerID,
		dep.State, dep.DesiredState, dep.RuntimeState, dep.LastError, dep.RestartCount,
		dep.LastTransitionAt, dep.LastReconcileAt, dep.LastStartAttemptAt, dep.FailureCount,
		dep.DeletedAt, dep.Generation, dep.ObservedGeneration, controllerRegistered,
		initialRebuildSkipped, time.Now().Unix(),
		boolToSQLiteInt(deploy), controlPlaneSingletonID, dep.ControllerUUID,
		boolToSQLiteInt(deploy),
	)
	if err != nil {
		return false, fmt.Errorf("failed to upsert system control plane: %w", err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to upsert system control plane: %w", err)
	}
	if rows == 0 {
		return false, nil
	}
	return true, d.upsertControlPlanePersistentVolumes(dep.ControllerUUID)
}

func (d *DB) upsertControlPlanePersistentVolumes(uuid string) error {
	for _, name := range []string{controlplane.VolumeDBName, controlplane.VolumeLogName} {
		if err := d.UpsertPersistentVolume(uuid, name, PersistentVolumeKindControlPlane, models.VolumeScopePrivate, ""); err != nil {
			return err
		}
	}
	return nil
}

// GetSystemControlPlane reads the singleton system control plane row.
// Returns found=false when no deployment is stored.
func (d *DB) GetSystemControlPlane() (*models.ControlPlaneDeployment, bool, error) {
	if d.Conn() == nil {
		return nil, false, errors.New("database is closed")
	}

	item := &models.ControlPlaneDeployment{}
	var controllerRegistered, initialRebuildSkipped int
	err := d.Conn().QueryRow(`SELECT
		controller_uuid, namespace, name, manifest_yaml, image, container_id,
		state, desired_state, runtime_state, last_error, restart_count,
		last_transition_at, last_reconcile_at, last_start_attempt_at, failure_count,
		deleted_at, generation, observed_generation, controller_registered, initial_rebuild_skipped
		FROM system_control_plane WHERE id = ?`, controlPlaneSingletonID).Scan(
		&item.ControllerUUID, &item.Namespace, &item.Name, &item.ManifestYAML, &item.Image, &item.ContainerID,
		&item.State, &item.DesiredState, &item.RuntimeState, &item.LastError, &item.RestartCount,
		&item.LastTransitionAt, &item.LastReconcileAt, &item.LastStartAttemptAt, &item.FailureCount,
		&item.DeletedAt, &item.Generation, &item.ObservedGeneration,
		&controllerRegistered, &initialRebuildSkipped,
	)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("failed to get system control plane: %w", err)
	}
	item.ControllerRegistered = controllerRegistered != 0
	item.InitialRebuildSkipped = initialRebuildSkipped != 0
	item.NormalizeDefaults()
	return item, true, nil
}

// MarkSystemControlPlaneRegistered records that the Controller knows this manifest, and
// whether the rebuild that can follow a registration is not to be expected. It returns
// false when the control plane was changed or deleted since the manifest was read.
func (d *DB) MarkSystemControlPlaneRegistered(controllerUUID, manifestYAML string, rebuildSkipped bool) (bool, error) {
	return d.updateControlPlaneRow(
		`UPDATE system_control_plane SET controller_registered = 1, initial_rebuild_skipped = ?
		WHERE controller_uuid = ? AND manifest_yaml = ?`,
		boolToSQLiteInt(rebuildSkipped), controllerUUID, manifestYAML)
}

// MarkSystemControlPlaneRebuildSkipped records that the rebuild after a registration was skipped.
func (d *DB) MarkSystemControlPlaneRebuildSkipped(controllerUUID string) (bool, error) {
	return d.updateControlPlaneRow(
		`UPDATE system_control_plane SET initial_rebuild_skipped = 1 WHERE controller_uuid = ?`, controllerUUID)
}

// ClearSystemControlPlaneRegistration forgets the registration (used on deprovision).
func (d *DB) ClearSystemControlPlaneRegistration() error {
	_, err := d.updateControlPlaneRow(
		`UPDATE system_control_plane SET controller_registered = 0, initial_rebuild_skipped = 0`)
	return err
}

func (d *DB) updateControlPlaneRow(query string, args ...any) (bool, error) {
	if d.Conn() == nil {
		return false, errors.New("database is closed")
	}
	res, err := d.Conn().Exec(query, args...)
	if err != nil {
		return false, fmt.Errorf("failed to update system control plane: %w", err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to update system control plane: %w", err)
	}
	return rows > 0, nil
}

func boolToSQLiteInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// DeleteSystemControlPlane removes the singleton system control plane row.
func (d *DB) DeleteSystemControlPlane() error {
	if d.Conn() == nil {
		return errors.New("database is closed")
	}
	if _, err := d.Conn().Exec(`DELETE FROM system_control_plane WHERE id = ?`, controlPlaneSingletonID); err != nil {
		return fmt.Errorf("failed to delete system control plane: %w", err)
	}
	return nil
}
