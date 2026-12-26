package processmanager

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/config"
	"github.com/eclipse-iofog/edgelet/internal/controlplane"
	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/store"
	"github.com/eclipse-iofog/edgelet/internal/volumereclaim"
	"github.com/eclipse-iofog/edgelet/internal/workloadmeta"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
)

var (
	ErrControlPlaneNotFound = errors.New("control plane deployment not found")
	// ErrControlPlaneRemoved means that the control plane was deleted while a command
	// was starting the controller, or while the command waited for its turn.
	ErrControlPlaneRemoved = errors.New("control plane deployment was deleted in the meantime")
)

// runControlPlaneCommand runs a command that starts the controller container and
// keeps reconcile away. run gets the record as it is once reconcile is done. A delete
// that came first, or that is waiting, wins.
func (pm *ProcessManager) runControlPlaneCommand(controllerUUID string, run func(stored *models.ControlPlaneDeployment) error) error {
	unlock := pm.lockControlPlane(controllerUUID)
	defer unlock()

	stored, found, err := store.GetInstance().GetSystemControlPlane()
	if err != nil {
		return err
	}
	if !found || stored.ControllerUUID != controllerUUID {
		return ErrControlPlaneRemoved
	}
	err = run(stored)
	if pm.controlPlaneRemovalRequested() {
		return ErrControlPlaneRemoved
	}
	return err
}

// SyncApplyControlPlaneDeployment persists and synchronously launches or recreates the controller container.
func (pm *ProcessManager) SyncApplyControlPlaneDeployment(item *models.ControlPlaneDeployment, progress LocalDeployProgressCallback) error {
	if item == nil {
		return errors.New("control plane deployment is nil")
	}
	if pm.containerManager == nil {
		return errors.New("process manager is not initialized")
	}
	return pm.runControlPlaneCommand(item.ControllerUUID, func(*models.ControlPlaneDeployment) error {
		return pm.applyControlPlaneLocked(item, progress)
	})
}

func (pm *ProcessManager) applyControlPlaneLocked(item *models.ControlPlaneDeployment, progress LocalDeployProgressCallback) error {
	item.NormalizeDefaults()
	nowSec := time.Now().Unix()
	item.DesiredState = "running"
	item.DeletedAt = nil
	item.LastStartAttemptAt = nowSec
	item.LastTransitionAt = nowSec

	container, contErr := pm.containerForControlPlane(item.ControllerUUID, item.ContainerID)
	if contErr != nil {
		return contErr
	}

	if container != nil {
		if err := pm.recreateControlPlaneDeploymentWithProgress(item, false, nowSec, progress); err != nil {
			return err
		}
	} else {
		pm.launchControlPlaneWithProgress(item, nowSec, progress)
	}

	got, found, err := store.GetInstance().GetSystemControlPlane()
	if err != nil {
		return err
	}
	if !found || got == nil {
		return errors.New("control plane deployment missing after apply")
	}
	if strings.EqualFold(strings.TrimSpace(got.RuntimeState), "failed") {
		if msg := strings.TrimSpace(got.LastError); msg != "" {
			return fmt.Errorf("%s", msg)
		}
		return errors.New("control plane launch failed")
	}
	return nil
}

// RestartControlPlaneDeployment bounces the singleton control plane container without
// deleting the system_control_plane row or re-registering with Pot.
func (pm *ProcessManager) RestartControlPlaneDeployment(item *models.ControlPlaneDeployment, pullImage bool) error {
	if item == nil {
		return errors.New("control plane deployment is nil")
	}
	if pm.containerManager == nil {
		return errors.New("process manager is not initialized")
	}
	return pm.runControlPlaneCommand(item.ControllerUUID, func(stored *models.ControlPlaneDeployment) error {
		return pm.restartControlPlaneLocked(stored, pullImage)
	})
}

func (pm *ProcessManager) restartControlPlaneLocked(item *models.ControlPlaneDeployment, pullImage bool) error {
	nowSec := time.Now().Unix()

	container, contErr := pm.containerForControlPlane(item.ControllerUUID, item.ContainerID)
	if contErr != nil {
		return contErr
	}

	if container == nil {
		pm.launchControlPlaneWithHook(item, nowSec)
		got, found, err := store.GetInstance().GetSystemControlPlane()
		if err != nil {
			return err
		}
		if !found || got == nil {
			return errors.New("control plane deployment missing after launch")
		}
		if strings.EqualFold(strings.TrimSpace(got.RuntimeState), "failed") {
			if msg := strings.TrimSpace(got.LastError); msg != "" {
				return fmt.Errorf("%s", msg)
			}
			return errors.New("control plane launch failed")
		}
		return nil
	}

	if pullImage || !engine.SupportsInPlaceRestart(pm.engineName) {
		return pm.recreateControlPlaneDeployment(item, pullImage, nowSec)
	}

	if err := pm.StopMicroservice(item.ControllerUUID); err != nil {
		item.LastError = err.Error()
		item.RuntimeState = "failed"
		item.State = item.RuntimeState
		item.LastTransitionAt = nowSec
		_ = saveControlPlaneStatus(item)
		return err
	}
	if err := pm.startLocalMicroservice(item.ControllerUUID); err != nil {
		item.LastError = err.Error()
		item.RuntimeState = "failed"
		item.State = item.RuntimeState
		item.LastTransitionAt = nowSec
		_ = saveControlPlaneStatus(item)
		return err
	}

	container, contErr = pm.containerForControlPlane(item.ControllerUUID, item.ContainerID)
	if contErr != nil {
		return contErr
	}
	if container != nil {
		item.ContainerID = container.ID
	}

	item.RuntimeState = "running"
	item.State = item.RuntimeState
	item.LastTransitionAt = nowSec
	if err := saveControlPlaneStatus(item); err != nil {
		return err
	}
	pm.syncControlPlaneDNS(item, true)

	var status *models.MicroserviceStatus
	if container != nil {
		status, _ = pm.getLocalContainerStatus(container.ID, item.ControllerUUID)
	}
	pm.syncControlPlaneProcessManagerStatus(item, container, status)
	return nil
}

// DeleteControlPlane stops the controller container, removes volumes, and deletes the singleton row.
// It ends an image pull for the controller and then waits until a running command or
// reconcile is done, so that none of them starts the controller again.
// It also removes controller containers that no record names, for example ones that an
// earlier version left behind. A node has one control plane at most.
func (pm *ProcessManager) DeleteControlPlane() error {
	end := pm.requestControlPlaneRemoval()
	storedUUID, _, _ := pm.lookupControlPlane()
	unlock := pm.lockControlPlane(storedUUID)
	defer unlock()
	defer end()

	item, found, err := store.GetInstance().GetSystemControlPlane()
	if err != nil {
		return err
	}
	found = found && item != nil

	if found {
		container, contErr := pm.containerForControlPlane(item.ControllerUUID, item.ContainerID)
		if contErr != nil {
			return contErr
		}
		if container != nil {
			if err := pm.removeLocalContainerByID(container.ID); err != nil {
				return fmt.Errorf("failed to remove control plane container: %w", err)
			}
		}
	}
	removed, err := pm.removeControllerContainers()
	for uuid := range removed {
		if !found || uuid != item.ControllerUUID {
			pm.removeControlPlaneVolumes(uuid)
		}
	}
	if err != nil {
		return err
	}
	if !found {
		if len(removed) == 0 {
			return ErrControlPlaneNotFound
		}
		return nil
	}

	pm.removeControlPlaneDNS(item.ControllerUUID)
	pm.removeControlPlaneVolumes(item.ControllerUUID)
	return store.GetInstance().DeleteSystemControlPlane()
}

// removeControllerContainers removes all controller containers of this node. It returns
// the microservice UUIDs that have no container left, also when others could not be removed.
func (pm *ProcessManager) removeControllerContainers() (removed map[string]struct{}, err error) {
	if pm.engine == nil {
		return nil, nil
	}
	containers, err := pm.engine.GetAllContainers()
	if err != nil {
		return nil, fmt.Errorf("failed to list control plane containers: %w", err)
	}
	removed = make(map[string]struct{})
	var left []string
	for _, container := range containers {
		if !workloadmeta.IsManagedByIofog(container.Labels) || !workloadmeta.IsControllerRole(container.Labels) {
			continue
		}
		uuid := workloadmeta.MicroserviceUIDFromLabels(container.Labels)
		if removeErr := pm.removeLocalContainerByID(container.ID); removeErr != nil {
			err = errors.Join(err, fmt.Errorf("failed to remove control plane container: %w", removeErr))
			left = append(left, uuid)
			continue
		}
		removed[uuid] = struct{}{}
	}
	for _, uuid := range left {
		delete(removed, uuid)
	}
	return removed, err
}

func (pm *ProcessManager) removeControlPlaneVolumes(uuid string) {
	uuid = strings.TrimSpace(uuid)
	if uuid == "" {
		return
	}
	db := store.GetInstance()
	disk := ""
	if db != nil {
		disk = strings.TrimSpace(db.DiskDirectory())
	}
	if disk == "" {
		if cfg := config.GetInstance(); cfg != nil {
			disk = strings.TrimSpace(cfg.DiskDirectory)
		}
	}
	if disk == "" {
		return
	}
	r := volumereclaim.New(db, disk)
	if err := r.DeleteControlPlane(uuid); err != nil {
		pm.logger.Warnf("control plane volume cleanup failed uuid=%s err=%v", uuid, err)
		return
	}
	for _, name := range []string{controlplane.VolumeDBName, controlplane.VolumeLogName} {
		path := store.PersistentVolumeHostPath(disk, uuid, name, models.VolumeScopePrivate)
		if err := os.RemoveAll(path); err != nil {
			pm.logger.Warnf("control plane volume path cleanup failed path=%s err=%v", path, err)
		}
	}
}
