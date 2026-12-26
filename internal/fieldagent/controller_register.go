package fieldagent

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/config"
	"github.com/eclipse-iofog/edgelet/internal/controlplane"
	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/store"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
)

const controllerRegisterInterval = 30 * time.Second

// controllerRegistration guards the registration of the controller microservice. Its state
// is in the control plane record, next to the manifest that it refers to.
type controllerRegistration struct {
	// requestMu allows one request at a time, so that an older manifest never arrives after
	// a newer one.
	requestMu sync.Mutex
	// accepted counts the requests that the Controller accepted.
	accepted atomic.Int64

	resetMu sync.Mutex
	resets  int
}

// resetControllerRegistration forgets the registration. A request that is running does not
// count any more.
func (fa *FieldAgent) resetControllerRegistration() {
	r := &fa.controllerRegistration
	r.resetMu.Lock()
	defer r.resetMu.Unlock()
	r.resets++
	if store.GetInstance().Conn() == nil {
		return
	}
	if err := store.GetInstance().ClearSystemControlPlaneRegistration(); err != nil {
		logging.LogWarn(moduleName, fmt.Sprintf("clear controller registration err=%v", err))
	}
}

func (r *controllerRegistration) resetCount() int {
	r.resetMu.Lock()
	defer r.resetMu.Unlock()
	return r.resets
}

// save records an accepted request, unless the node was deprovisioned (resets) or the
// control plane deployed again or deleted since the request was built.
func (r *controllerRegistration) save(cp *models.ControlPlaneDeployment, rebuildSkipped bool, resets int) (bool, error) {
	r.resetMu.Lock()
	defer r.resetMu.Unlock()
	if r.resets != resets {
		return false, nil
	}
	return store.GetInstance().MarkSystemControlPlaneRegistered(cp.ControllerUUID, cp.ManifestYAML, rebuildSkipped)
}

func (fa *FieldAgent) controllerRegisterWorker() {
	defer fa.wg.Done()

	timer := time.NewTimer(controllerRegisterInterval)
	defer timer.Stop()

	for {
		select {
		case <-fa.ctx.Done():
			return
		case <-timer.C:
			fa.SyncControllerRegister()
			timer.Reset(controllerRegisterInterval)
		}
	}
}

// SyncControllerRegister tells the Controller what the controller microservice of this node
// runs, unless it knows already. The worker repeats it until it succeeds. It returns true
// when this call registered the current control plane.
func (fa *FieldAgent) SyncControllerRegister() bool {
	fa.controllerRegistration.requestMu.Lock()
	defer fa.controllerRegistration.requestMu.Unlock()
	resets := fa.controllerRegistration.resetCount()
	if fa.NotProvisioned() || !fa.IsControllerConnected(false) {
		return false
	}
	if fa.getAPIClient() == nil {
		return false
	}

	cp, found, err := store.GetInstance().GetSystemControlPlane()
	if err != nil || !found || cp == nil {
		return false
	}
	cp.NormalizeDefaults()
	controllerUUID := strings.TrimSpace(cp.ControllerUUID)
	if controllerUUID == "" {
		return false
	}
	if cp.ControllerRegistered {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(cp.DesiredState), "running") {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(cp.RuntimeState), "running") {
		return false
	}
	if cp.ObservedGeneration < cp.Generation {
		return false // the last deploy failed, the container still has the image from before
	}
	if fa.processManager == nil {
		return false
	}
	container, err := fa.processManager.GetContainerForMicroservice(controllerUUID)
	if err != nil || container == nil {
		logging.LogDebug(moduleName, fmt.Sprintf("controller register waiting for running container uuid=%s", controllerUUID))
		return false
	}

	body, err := buildControllerRegisterBody(fa.config, cp)
	if err != nil {
		logging.LogWarn(moduleName, fmt.Sprintf("controller register body build failed uuid=%s err=%v", controllerUUID, err))
		return false
	}

	parentCtx := fa.ctx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(parentCtx, 30*time.Second)
	apiClient := fa.getAPIClient()
	if apiClient == nil {
		cancel()
		return false
	}
	result, reqErr := apiClient.Request(ctx, "controller/register", POST, nil, body)
	known := fa.FindLatestMicroserviceByUUID(controllerUUID) != nil
	withoutPorts := known && isPortNotAvailable(reqErr)
	if withoutPorts {
		// Controller v3.9.6 and earlier refuse the ports that the controller itself has.
		// Without ports in the request they keep the stored ones and take the rest.
		logging.LogWarn(moduleName, fmt.Sprintf(
			"controller register uuid=%s without ports, the Controller keeps the ones it has: %v", controllerUUID, reqErr))
		delete(body, "ports")
		result, reqErr = apiClient.Request(ctx, "controller/register", POST, nil, body)
	}
	cancel()
	if reqErr != nil {
		logging.LogWarn(moduleName, fmt.Sprintf("controller register request failed uuid=%s err=%v", controllerUUID, reqErr))
		return false
	}

	respUUID, ok := result["uuid"].(string)
	if !ok || strings.TrimSpace(respUUID) == "" {
		respUUID = controllerUUID
	}
	if strings.TrimSpace(respUUID) != controllerUUID {
		logging.LogWarn(moduleName, fmt.Sprintf(
			"controller register uuid mismatch request=%s response=%s",
			controllerUUID,
			respUUID,
		))
		return false
	}

	fa.controllerRegistration.accepted.Add(1)
	// A rebuild follows when the Controller creates the microservice, and in v3.9.6 and
	// earlier also when it updates it.
	expectRebuild := !known || withoutPorts
	saved, err := fa.controllerRegistration.save(cp, !expectRebuild, resets)
	if err != nil {
		logging.LogWarn(moduleName, fmt.Sprintf("persist controller registered uuid=%s err=%v", controllerUUID, err))
		return false
	}
	if !saved {
		return false
	}
	logging.LogInfo(moduleName, fmt.Sprintf("controller microservice registered uuid=%s", controllerUUID))
	return true
}

var portNotAvailable = regexp.MustCompile(`Port '\d+' is not available`)

func isPortNotAvailable(err error) bool {
	return err != nil && strings.Contains(err.Error(), "status 400") && portNotAvailable.MatchString(err.Error())
}

func buildControllerRegisterBody(cfg *config.Config, cp *models.ControlPlaneDeployment) (map[string]any, error) {
	if cp == nil {
		return nil, errors.New("control plane deployment is nil")
	}
	doc, err := models.ParseControlPlaneManifest(cp.ManifestYAML)
	if err != nil {
		return nil, err
	}
	image := doc.ManifestControllerImage()
	ms, err := controlplane.BuildMicroserviceFromControlPlane(doc, cp.ControllerUUID, image)
	if err != nil {
		return nil, err
	}

	archID := config.ArchitectureCode(cfg.Arch)
	body := map[string]any{
		"uuid":       strings.TrimSpace(cp.ControllerUUID),
		"name":       "controller",
		"schedule":   0,
		"images":     []map[string]any{{"containerImage": image, "archId": archID}},
		"registryId": ms.RegistryID,
	}
	if len(ms.PortMappings) > 0 {
		body["ports"] = portMappingsToRegisterBody(ms.PortMappings)
	}
	if len(ms.VolumeMappings) > 0 {
		body["volumeMappings"] = volumeMappingsToRegisterBody(ms.VolumeMappings)
	}
	envMap, err := controlplane.BuildControllerEnv(doc, cp.ControllerUUID)
	if err != nil {
		return nil, err
	}
	body["env"] = envVarsToRegisterBody(envMap)
	if len(ms.CapAdd) > 0 {
		body["capAdd"] = capabilitiesToRegisterBody(ms.CapAdd)
	}
	if ms.Runtime != nil && strings.TrimSpace(*ms.Runtime) != "" {
		body["runtime"] = strings.TrimSpace(*ms.Runtime)
	}
	if ms.HostNetworkMode {
		body["hostNetworkMode"] = true
	}
	if ms.Config != nil {
		body["config"] = *ms.Config
	}
	return body, nil
}

func portMappingsToRegisterBody(mappings []*models.PortMapping) []map[string]any {
	out := make([]map[string]any, 0, len(mappings))
	for _, pm := range mappings {
		if pm == nil {
			continue
		}
		protocol := "tcp"
		if pm.UDP {
			protocol = "udp"
		}
		out = append(out, map[string]any{
			"internal": pm.Inside,
			"external": pm.Outside,
			"protocol": protocol,
		})
	}
	return out
}

func volumeMappingsToRegisterBody(mappings []*models.VolumeMapping) []map[string]any {
	out := make([]map[string]any, 0, len(mappings))
	for _, vm := range mappings {
		if vm == nil {
			continue
		}
		typeName := "bind"
		switch vm.Type {
		case models.VolumeMappingTypeVolume:
			typeName = "volume"
		case models.VolumeMappingTypeVolumeMount:
			typeName = "volumeMount"
		}
		out = append(out, map[string]any{
			"hostDestination":      vm.HostDestination,
			"containerDestination": vm.ContainerDestination,
			"accessMode":           vm.AccessMode,
			"type":                 typeName,
		})
	}
	return out
}

func envVarsToRegisterBody(env map[string]string) []map[string]any {
	out := make([]map[string]any, 0, len(env))
	for key, value := range env {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		out = append(out, map[string]any{
			"key":   key,
			"value": value,
		})
	}
	return out
}

func capabilitiesToRegisterBody(caps []string) []string {
	out := make([]string, 0, len(caps))
	for _, capName := range caps {
		capName = strings.TrimSpace(capName)
		if capName == "" {
			continue
		}
		out = append(out, capName)
	}
	return out
}
