package fieldagent

import (
	"fmt"
	"strings"

	"github.com/eclipse-iofog/edgelet/internal/controlplane"
	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/store"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
	"github.com/eclipse-iofog/edgelet/pkg/imageref"
	"gopkg.in/yaml.v3"
)

// storedMicroserviceList stands for a list that was applied when it arrived.
const storedMicroserviceList = int64(-1)

// reconcileControllerMicroservice applies what the Controller changed on the controller
// microservice of this node. accepted is the number of accepted registrations before the
// list was requested, or storedMicroserviceList.
func (fa *FieldAgent) reconcileControllerMicroservice(microservices []*models.Microservice, accepted int64) {
	if len(microservices) == 0 {
		return
	}
	db := store.GetInstance()
	if db.Conn() == nil {
		return
	}
	cp, found, err := db.GetSystemControlPlane()
	if err != nil || !found || cp == nil {
		return
	}
	// Read after the record: a registration makes the Controller announce a new list, and an
	// older one still has the image from before.
	useImage := cp.ControllerRegistered && accepted == fa.controllerRegistration.accepted.Load()
	cp.NormalizeDefaults()
	cpUUID := strings.TrimSpace(cp.ControllerUUID)
	if cpUUID == "" {
		return
	}

	var controllerMS *models.Microservice
	for _, ms := range microservices {
		if ms == nil {
			continue
		}
		if strings.TrimSpace(ms.MicroserviceUUID) != cpUUID {
			continue
		}
		if ms.IsController {
			controllerMS = ms
			break
		}
		controllerMS = ms
		ms.IsController = true
	}
	if controllerMS == nil {
		return
	}

	if controllerMS.Delete {
		logging.LogWarn(moduleName, fmt.Sprintf(
			"ignoring delete request for controller microservice uuid=%s while control plane deployment exists",
			cpUUID,
		))
		controllerMS.Delete = false
	}

	changed := false
	pullOnRecreate := false
	if controllerMS.Rebuild {
		controllerMS.Rebuild = false
		if cp.ControllerRegistered && !cp.InitialRebuildSkipped {
			if saved, err := db.MarkSystemControlPlaneRebuildSkipped(cpUUID); err != nil {
				logging.LogWarn(moduleName, fmt.Sprintf("persist controller initial rebuild skipped uuid=%s err=%v", cpUUID, err))
			} else if saved {
				clearStoredControllerRebuild(cpUUID)
			}
			logging.LogDebug(moduleName, fmt.Sprintf(
				"skipping initial controller rebuild after register uuid=%s",
				cpUUID,
			))
		} else {
			changed = true
			pullOnRecreate = true
		}
	}

	potImage := strings.TrimSpace(controllerMS.ImageName)
	cpImage := strings.TrimSpace(cp.Image)
	if useImage && potImage != "" && cpImage != "" {
		doc, parseErr := models.ParseControlPlaneManifest(cp.ManifestYAML)
		if parseErr != nil {
			logging.LogWarn(moduleName, fmt.Sprintf("controller reconcile manifest parse failed: %v", parseErr))
			return
		}
		registry := resolveControllerReconcileRegistry(controllerMS.RegistryID, doc)
		registryURL, fromCache := imageref.MatchParamsOptional(registry.URL)
		// cp.Image is the local name that the container was created from. It can be a
		// cached image from another registry, so the image of the manifest is compared.
		if manifestImage := strings.TrimSpace(doc.ManifestControllerImage()); manifestImage != "" {
			cpImage = manifestImage
		}
		imageChanged := !imageref.Match(potImage, cpImage, registryURL, fromCache)
		registryChanged := controllerRegistryDrift(controllerMS.RegistryID, doc)
		if imageChanged || registryChanged {
			if imageChanged {
				doc.Spec.Controller.Image = potImage
				cp.Image = potImage
			}
			if registryChanged {
				regID := controllerMS.RegistryID
				doc.Spec.Controller.Registry = &regID
			}
			manifestYAML, marshalErr := yaml.Marshal(doc)
			if marshalErr != nil {
				logging.LogWarn(moduleName, fmt.Sprintf("controller reconcile manifest marshal failed: %v", marshalErr))
				return
			}
			cp.ManifestYAML = string(manifestYAML)
			changed = true
		}
	}

	if !changed {
		return
	}

	cp.Generation++
	cp.LastTransitionAt = cp.LastReconcileAt
	saved, err := db.UpdateSystemControlPlane(cp)
	if err != nil {
		logging.LogWarn(moduleName, fmt.Sprintf("controller reconcile persist failed uuid=%s err=%v", cpUUID, err))
		return
	}
	if !saved {
		return // deleted in the meantime
	}
	if pullOnRecreate {
		clearStoredControllerRebuild(cpUUID)
	}
	if pullOnRecreate && fa.processManager != nil {
		fa.processManager.SetControlPlanePullOnRecreate(true)
	}
	if fa.processManager != nil {
		fa.processManager.MarkReconcile(cpUUID)
	}
	logging.LogInfo(moduleName, fmt.Sprintf("merged controller microservice spec uuid=%s generation=%d", cpUUID, cp.Generation))
}

// clearStoredControllerRebuild clears the stored rebuild request once the control plane
// deployment has it, so that the next start of Edgelet does not repeat it.
func clearStoredControllerRebuild(cpUUID string) {
	if err := store.GetInstance().ClearControllerMicroserviceRebuild(cpUUID); err != nil {
		logging.LogWarn(moduleName, fmt.Sprintf("clear controller rebuild request uuid=%s err=%v", cpUUID, err))
	}
}

func resolveControllerReconcileRegistry(potRegistryID int, doc *models.ControlPlaneManifest) *models.Registry {
	regID := potRegistryID
	if regID <= 0 && doc != nil {
		if id, ok := doc.ControllerRegistryID(); ok {
			regID = id
		}
	}
	if regID > 0 {
		if reg, err := store.GetInstance().GetLocalRegistry(regID); err == nil && reg != nil {
			return reg
		}
	}
	return models.NewRegistry(2, "from_cache", true, "", "", "")
}

func controllerRegistryDrift(potRegistryID int, doc *models.ControlPlaneManifest) bool {
	if potRegistryID <= 0 || doc == nil {
		return false
	}
	manifestRegID, ok := doc.ControllerRegistryID()
	if !ok {
		manifestRegID = controlplane.DefaultRegistryID // what the registration sends
	}
	return potRegistryID != manifestRegID
}
