//revive:disable:nested-structs
package runtimeapi

import (
	"bytes"
	"cmp"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"sync"

	"github.com/eclipse-iofog/edgelet/internal/buildmeta"
	"github.com/eclipse-iofog/edgelet/internal/config"
	"github.com/eclipse-iofog/edgelet/internal/fieldagent"
	"github.com/eclipse-iofog/edgelet/internal/knowledgecatalog"
	"github.com/eclipse-iofog/edgelet/internal/knowledgemanager"
	"github.com/eclipse-iofog/edgelet/internal/modelcatalog"
	"github.com/eclipse-iofog/edgelet/internal/modelmanager"
	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/network"
	"github.com/eclipse-iofog/edgelet/internal/processmanager"
	"github.com/eclipse-iofog/edgelet/internal/pruning"
	"github.com/eclipse-iofog/edgelet/internal/statusreporter"
	"github.com/eclipse-iofog/edgelet/internal/store"
	"github.com/eclipse-iofog/edgelet/internal/utils"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
	"github.com/eclipse-iofog/edgelet/internal/workloadmeta"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
	"github.com/eclipse-iofog/edgelet/pkg/imageref"
	"github.com/google/uuid"
	"gopkg.in/yaml.v3"
)

const runtimeAPIModuleName = "Runtime API Facade"

var ErrRuntimeClassUnsupported = errors.New("runtimeclass is supported only when containerEngine=edgelet")

// ErrRuntimeClassManagedName is returned when a local apply targets a name the
// controller currently manages on this provisioned node.
type ErrRuntimeClassManagedName struct {
	Name string
}

func (e *ErrRuntimeClassManagedName) Error() string {
	name := ""
	if e != nil {
		name = strings.TrimSpace(strings.ToLower(e.Name))
	}
	return fmt.Sprintf("cannot apply a local RuntimeClass named %q while a controller-managed runtime class occupies that name", name)
}

func (e *ErrRuntimeClassManagedName) Details() map[string]any {
	name := ""
	if e != nil {
		name = strings.TrimSpace(strings.ToLower(e.Name))
	}
	return map[string]any{
		"runtimeClassName": name,
		"source":           models.RuntimeClassSourceManaged,
	}
}

const (
	RuntimeClassStageWriteConfig     = "write_config"
	RuntimeClassStageStopRuntime     = "stop_runtime"
	RuntimeClassStageStartRuntime    = "start_runtime"
	RuntimeClassStageWaitCRIReady    = "wait_cri_ready"
	RuntimeClassStageVerifyStability = "verify_stability"
	RuntimeClassStageRollbackConfig  = "rollback_config"
	RuntimeClassStageEscalateRestart = "escalate_restart"
	RuntimeClassStageDone            = "done"
)

func NormalizeRuntimeClassOperationStage(stage string) string {
	normalized := strings.TrimSpace(strings.ToLower(stage))
	switch normalized {
	case RuntimeClassStageWriteConfig,
		RuntimeClassStageStopRuntime,
		RuntimeClassStageStartRuntime,
		RuntimeClassStageWaitCRIReady,
		RuntimeClassStageVerifyStability,
		RuntimeClassStageRollbackConfig,
		RuntimeClassStageEscalateRestart,
		RuntimeClassStageDone:
		return normalized
	case "persisting":
		return RuntimeClassStageWriteConfig
	case "reconfiguring":
		return RuntimeClassStageStopRuntime
	default:
		return ""
	}
}

type ErrReservedRuntimeClassDelete struct {
	Name string
}

func (e *ErrReservedRuntimeClassDelete) Error() string {
	return fmt.Sprintf("runtimeclass delete is not allowed for reserved runtime name: %s", strings.TrimSpace(strings.ToLower(e.Name)))
}

func (e *ErrReservedRuntimeClassDelete) Details() map[string]any {
	return map[string]any{
		"runtimeClassName": strings.TrimSpace(strings.ToLower(e.Name)),
	}
}

type ErrRuntimeClassInUse struct {
	Name                      string
	RuntimeNames              []string
	BlockingMicroserviceUuids []string
}

func (e *ErrRuntimeClassInUse) Error() string {
	name := strings.TrimSpace(strings.ToLower(e.Name))
	runtimeUsed := ""
	if len(e.RuntimeNames) > 0 {
		runtimeUsed = strings.TrimSpace(e.RuntimeNames[0])
	}
	firstUUID := ""
	if len(e.BlockingMicroserviceUuids) > 0 {
		firstUUID = strings.TrimSpace(e.BlockingMicroserviceUuids[0])
	}
	return fmt.Sprintf("cannot delete runtimeclass '%s': microservice uuid=%s is still using runtime '%s'; delete dependent microservices first", name, firstUUID, runtimeUsed)
}

func (e *ErrRuntimeClassInUse) Details() map[string]any {
	return map[string]any{
		"runtimeClassName":          strings.TrimSpace(strings.ToLower(e.Name)),
		"runtimeNames":              append([]string{}, e.RuntimeNames...),
		"blockingMicroserviceUuids": append([]string{}, e.BlockingMicroserviceUuids...),
	}
}

type ErrRuntimeClassOperation struct {
	Stage string
	Err   error
}

func (e *ErrRuntimeClassOperation) Error() string {
	if e == nil || e.Err == nil {
		return "runtimeclass operation failed"
	}
	return e.Err.Error()
}

func (e *ErrRuntimeClassOperation) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func (e *ErrRuntimeClassOperation) Details() map[string]any {
	stage := NormalizeRuntimeClassOperationStage(e.Stage)
	if stage == "" {
		return nil
	}
	return map[string]any{
		"stage": stage,
	}
}

func wrapRuntimeClassOperationError(stage string, err error) error {
	if err == nil {
		return nil
	}
	normalizedStage := NormalizeRuntimeClassOperationStage(stage)
	if normalizedStage == "" {
		normalizedStage = RuntimeClassStageWriteConfig
	}
	return &ErrRuntimeClassOperation{
		Stage: normalizedStage,
		Err:   err,
	}
}

const (
	PruneModeDangling   = "dangling"
	PruneModeContainers = "containers"
	PruneModeVolumes    = "volumes"
	PruneModeAll        = "all"
)

// Facade is a thin runtime adapter used by EdgeletAPI handlers.
// It intentionally delegates to existing modules to preserve daemon behavior.
type Facade struct {
	cfg  *config.Config
	fa   *fieldagent.FieldAgent
	sr   *statusreporter.StatusReporter
	db   *store.DB
	prun *pruning.Manager

	modelsMu sync.Mutex
	models   *modelmanager.Manager

	knowledgeMu sync.Mutex
	knowledge   *knowledgemanager.Manager
}

// DeployProgressCallback reports deploy stage transitions from runtime flow.
type DeployProgressCallback func(stage string, message string)

const (
	DeployStageParsing    = "parsing"
	DeployStagePulling    = "pulling"
	DeployStageCreating   = "creating"
	DeployStageStarting   = "starting"
	DeployStagePersisting = "persisting"
	DeployStageDone       = "done"
)

func emitDeployProgress(cb DeployProgressCallback, stage, message string) {
	if cb != nil {
		cb(stage, message)
	}
}

// ErrAmbiguousMicroserviceSelector indicates selector matched multiple targets.
type ErrAmbiguousMicroserviceSelector struct {
	Matches []string
}

func (e *ErrAmbiguousMicroserviceSelector) Error() string {
	if e == nil || len(e.Matches) == 0 {
		return "ambiguous microservice selector"
	}
	return fmt.Sprintf("ambiguous selector; matches: %s", strings.Join(e.Matches, ", "))
}

var errMicroserviceNotFound = errors.New("microservice not found")

// IsMicroserviceNotFound reports that no microservice matches a selector.
func IsMicroserviceNotFound(err error) bool {
	return errors.Is(err, errMicroserviceNotFound)
}

// NewFacade returns a singleton-backed runtime facade.
func NewFacade() *Facade {
	return &Facade{
		cfg:  config.GetInstance(),
		fa:   fieldagent.GetInstance(),
		sr:   statusreporter.GetInstance(),
		db:   store.GetInstance(),
		prun: pruning.GetInstance(),
	}
}

// Provision provisions the agent.
func (f *Facade) Provision(provisioningKey string) error {
	return f.fa.Provision(provisioningKey)
}

// Deprovision deprovisions the agent.
// purgeVolumes destroys workload persistent VOLUME claims; control-plane
// volumes are never purged. Shared names stay while any consumer remains.
func (f *Facade) Deprovision(scope string, purgeVolumes bool) error {
	normalized := strings.ToLower(strings.TrimSpace(scope))
	if normalized == "" {
		normalized = fieldagent.DeprovisionScopeAll
	}
	switch normalized {
	case fieldagent.DeprovisionScopeAll, fieldagent.DeprovisionScopeLocal:
		return f.fa.DeprovisionWithOptions(false, normalized, purgeVolumes)
	default:
		return fmt.Errorf("invalid deprovision scope %q (allowed: %s|%s)", scope, fieldagent.DeprovisionScopeAll, fieldagent.DeprovisionScopeLocal)
	}
}

func normalizePruneMode(mode string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(mode))
	if normalized == "" {
		return PruneModeDangling, nil
	}
	switch normalized {
	case PruneModeDangling, PruneModeContainers, PruneModeVolumes, PruneModeAll:
		return normalized, nil
	default:
		return "", fmt.Errorf("invalid prune mode %q (allowed: %s|%s|%s|%s)", mode, PruneModeDangling, PruneModeContainers, PruneModeVolumes, PruneModeAll)
	}
}

// Prune triggers runtime prune for the requested mode.
func (f *Facade) Prune(mode string) (map[string]any, error) {
	normalizedMode, err := normalizePruneMode(mode)
	if err != nil {
		return nil, err
	}
	pm := processmanager.GetInstance()
	result := map[string]any{
		"status": "ok",
		"mode":   normalizedMode,
		"engine": currentEngineName(f.cfg),
	}
	switch normalizedMode {
	case PruneModeDangling:
		report, pruneErr := pm.PruneDanglingImages()
		if pruneErr != nil {
			return nil, pruneErr
		}
		deleted := make([]string, 0)
		reclaimed := int64(0)
		deletedCount := 0
		if report != nil {
			deleted = append(deleted, report.Deleted...)
			reclaimed = report.SpaceReclaimedBytes
			deletedCount = report.DeletedCount
		}
		slices.Sort(deleted)
		result["deleted"] = deleted
		result["deletedCount"] = deletedCount
		result["spaceReclaimedBytes"] = reclaimed
		result["spaceReclaimedHuman"] = humanBytes(reclaimed)
		if err := f.attachUnusedLocalModelPrune(result); err != nil {
			return nil, err
		}
		result["message"] = "pruned dangling images and unused local models"
	case PruneModeContainers:
		report, pruneErr := pm.PruneContainers()
		if pruneErr != nil {
			return nil, pruneErr
		}
		deleted := make([]string, 0)
		deletedCount := 0
		if report != nil {
			deleted = append(deleted, report.Deleted...)
			deletedCount = report.DeletedCount
		}
		slices.Sort(deleted)
		result["deleted"] = deleted
		result["deletedCount"] = deletedCount
		result["message"] = "pruned containers"
	case PruneModeVolumes:
		return nil, ErrSystemPruneVolumes
	case PruneModeAll:
		var (
			containerReport *engine.ContainerPruneReport
			imageReport     *engine.ImagePruneReport
			errorsByStep    = map[string]string{}
		)
		if r, pruneErr := pm.PruneContainers(); pruneErr != nil {
			errorsByStep["containers"] = pruneErr.Error()
		} else {
			containerReport = r
		}
		if r, pruneErr := pm.PruneDanglingImages(); pruneErr != nil {
			errorsByStep["images"] = pruneErr.Error()
		} else {
			imageReport = r
		}
		modelReport, modelErr := f.pruneUnusedLocalModels()
		if modelErr != nil {
			errorsByStep["models"] = modelErr.Error()
		}
		containerDeleted := make([]string, 0)
		containerDeletedCount := 0
		if containerReport != nil {
			containerDeleted = append(containerDeleted, containerReport.Deleted...)
			containerDeletedCount = containerReport.DeletedCount
		}
		slices.Sort(containerDeleted)
		imageDeleted := make([]string, 0)
		imageDeletedCount := 0
		imageReclaimed := int64(0)
		if imageReport != nil {
			imageDeleted = append(imageDeleted, imageReport.Deleted...)
			imageDeletedCount = imageReport.DeletedCount
			imageReclaimed = imageReport.SpaceReclaimedBytes
		}
		slices.Sort(imageDeleted)
		result["containersDeleted"] = containerDeleted
		result["containersDeletedCount"] = containerDeletedCount
		result["volumesDeleted"] = []string{}
		result["volumesDeletedCount"] = 0
		result["imagesDeleted"] = imageDeleted
		result["imagesDeletedCount"] = imageDeletedCount
		attachModelPruneReport(result, modelReport)
		result["deletedCount"] = containerDeletedCount + imageDeletedCount + modelRemovedCount(modelReport)
		result["spaceReclaimedBytes"] = imageReclaimed
		result["spaceReclaimedHuman"] = humanBytes(imageReclaimed)
		if len(errorsByStep) > 0 {
			result["status"] = "partial"
			result["errors"] = errorsByStep
			result["message"] = "pruned containers, dangling images, and unused local models with partial failures"
		} else {
			result["message"] = "pruned containers, dangling images, and unused local models"
		}
	default:
		return nil, fmt.Errorf("unsupported prune mode %q", normalizedMode)
	}
	return result, nil
}

func (f *Facade) pruneUnusedLocalModels() (*modelmanager.PruneReport, error) {
	if f == nil {
		return nil, errors.New("runtime facade is not initialized")
	}
	return f.modelManager().PruneDangling()
}

func (f *Facade) attachUnusedLocalModelPrune(result map[string]any) error {
	report, err := f.pruneUnusedLocalModels()
	if err != nil {
		return err
	}
	attachModelPruneReport(result, report)
	return nil
}

func attachModelPruneReport(result map[string]any, report *modelmanager.PruneReport) {
	if result == nil {
		return
	}
	removed := make([]string, 0)
	if report != nil {
		removed = append(removed, report.Removed...)
	}
	slices.Sort(removed)
	result["modelsRemoved"] = removed
	result["modelsRemovedCount"] = len(removed)
}

func modelRemovedCount(report *modelmanager.PruneReport) int {
	if report == nil {
		return 0
	}
	return len(report.Removed)
}

// ListImages returns normalized image list for local runtime engine.
func (f *Facade) ListImages() ([]map[string]any, error) {
	items, err := processmanager.GetInstance().ListImages()
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		engineName := strings.TrimSpace(item.Engine)
		if engineName == "" {
			engineName = currentEngineName(f.cfg)
		}
		createdAt := ""
		if !item.CreatedAt.IsZero() {
			createdAt = item.CreatedAt.UTC().Format(time.RFC3339)
		}
		out = append(out, imageInfoToMap(item, engineName, createdAt))
	}
	return out, nil
}

func imageInfoToMap(item engine.ImageInfo, engineName, createdAt string) map[string]any {
	repo := strings.TrimSpace(item.Repository)
	tag := strings.TrimSpace(item.Tag)
	if repo == "" {
		repo = "<none>"
	}
	if tag == "" {
		tag = "<none>"
	}
	shortID := strings.TrimSpace(item.ShortID)
	if shortID == "" {
		shortID = strings.TrimPrefix(strings.TrimSpace(item.ID), "sha256:")
		if len(shortID) > 12 {
			shortID = shortID[:12]
		}
	}
	entry := map[string]any{
		"id":             item.ID,
		"shortId":        shortID,
		"repository":     repo,
		"tag":            tag,
		"digest":         item.Digest,
		"createdAt":      createdAt,
		"diskUsageBytes": item.DiskUsageBytes,
		"diskUsageHuman": humanBytes(item.DiskUsageBytes),
		"engine":         engineName,
	}
	if item.ContentSizeBytes >= 0 {
		entry["contentSizeBytes"] = item.ContentSizeBytes
		entry["contentSizeHuman"] = humanBytes(item.ContentSizeBytes)
	} else {
		entry["contentSizeBytes"] = nil
		entry["contentSizeHuman"] = nil
	}
	if item.InUse >= 0 {
		entry["inUse"] = item.InUse
	} else {
		entry["inUse"] = nil
	}
	return entry
}

// PullImage pulls an image with optional registry id and platform selector.
func (f *Facade) PullImage(imageRef string, registryID *int, platform string) (string, error) {
	imageRef = strings.TrimSpace(imageRef)
	if imageRef == "" {
		return "", errors.New("image is required")
	}
	resolvedImage := imageRef
	var reg *models.Registry
	if registryID != nil {
		if *registryID <= 0 {
			return "", errors.New("registryId must be greater than zero")
		}
		item, err := f.db.GetLocalRegistry(*registryID)
		if err != nil || item == nil {
			return "", fmt.Errorf("registryId %d not found", *registryID)
		}
		if strings.EqualFold(strings.TrimSpace(item.URL), "from_cache") {
			return "", fmt.Errorf("registryId %d cannot be used for pull (from_cache)", *registryID)
		}
		if err := models.RequireOCIForImagePull(item); err != nil {
			return "", err
		}
		reg = item
		resolvedImage, _, _ = imageref.ResolveForRegistry(imageRef, item.URL)
	}
	if p := strings.TrimSpace(platform); p != "" {
		if !isValidOCIPlatform(p) {
			return "", errors.New("platform must follow os/arch[/variant] format")
		}
	}
	if err := processmanager.GetInstance().PullImage(resolvedImage, reg, strings.TrimSpace(platform)); err != nil {
		return resolvedImage, err
	}
	return resolvedImage, nil
}

// PullImageWithProgress pulls an image while reporting progress updates.
func (f *Facade) PullImageWithProgress(imageRef string, registryID *int, platform string, onProgress func(float32)) (string, error) {
	imageRef = strings.TrimSpace(imageRef)
	if imageRef == "" {
		return "", errors.New("image is required")
	}
	resolvedImage := imageRef
	var reg *models.Registry
	if registryID != nil {
		if *registryID <= 0 {
			return "", errors.New("registryId must be greater than zero")
		}
		item, err := f.db.GetLocalRegistry(*registryID)
		if err != nil || item == nil {
			return "", fmt.Errorf("registryId %d not found", *registryID)
		}
		if strings.EqualFold(strings.TrimSpace(item.URL), "from_cache") {
			return "", fmt.Errorf("registryId %d cannot be used for pull (from_cache)", *registryID)
		}
		if err := models.RequireOCIForImagePull(item); err != nil {
			return "", err
		}
		reg = item
		resolvedImage, _, _ = imageref.ResolveForRegistry(imageRef, item.URL)
	}
	if p := strings.TrimSpace(platform); p != "" {
		if !isValidOCIPlatform(p) {
			return "", errors.New("platform must follow os/arch[/variant] format")
		}
	}
	if err := processmanager.GetInstance().PullImageWithProgress(resolvedImage, reg, strings.TrimSpace(platform), onProgress); err != nil {
		return resolvedImage, err
	}
	return resolvedImage, nil
}

// LoadImageFromPath imports a daemon-local image archive path.
func (f *Facade) LoadImageFromPath(path string) ([]engine.LoadedImage, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("path is required")
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("failed to access path: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("path must point to a regular file")
	}
	return processmanager.GetInstance().LoadImageFromPath(path)
}

// RemoveImage removes an image by selector (id, id prefix, name:tag, or digest).
func (f *Facade) RemoveImage(selector string) (string, error) {
	ref, err := f.ResolveImageDeleteRef(selector)
	if err != nil {
		return "", err
	}
	if err := processmanager.GetInstance().RemoveImage(ref); err != nil {
		return "", err
	}
	return ref, nil
}

// ListRuntimeMicroservices returns process-manager tracked microservices.
func (f *Facade) ListRuntimeMicroservices() []map[string]any {
	pmStatus := f.sr.GetProcessManagerStatus()
	capHint := 0
	if pmStatus != nil {
		capHint = len(pmStatus.MicroservicesStatus)
	}
	result := make([]map[string]any, 0, capHint)
	msByUUID := make(map[string]*models.Microservice)
	for _, ms := range f.fa.GetLatestMicroservices() {
		msByUUID[ms.MicroserviceUUID] = ms
	}
	localByUUID := make(map[string]*models.LocalDeployedMicroservice)
	if locals, err := f.db.ListLocalWorkloads(); err == nil {
		for _, item := range locals {
			localByUUID[item.LocalUUID] = item
		}
	}

	controlPlane, hasControlPlane := f.controlPlaneDeploymentRow()
	controlPlaneUUID := ""
	if hasControlPlane {
		controlPlaneUUID = strings.TrimSpace(controlPlane.ControllerUUID)
	}

	suppressedManaged := 0
	if pmStatus != nil {
		for uuid, status := range pmStatus.MicroservicesStatus {
			if controlPlaneUUID != "" && uuid == controlPlaneUUID {
				suppressedManaged++
				continue
			}
			if shouldSuppressManagedRuntimeEntry(uuid, status, msByUUID, localByUUID) {
				suppressedManaged++
				continue
			}
			name := ""
			application := ""
			image := ""
			if ms, ok := msByUUID[uuid]; ok {
				name = ms.MicroserviceName
				application = ms.ApplicationName
				image = ms.ImageName
			}
			entry := map[string]any{
				"uuid":        uuid,
				"name":        name,
				"application": application,
				"source":      "managed",
				"type":        "managed",
				"state":       strings.ToLower(string(status.Status)),
				"containerId": status.ContainerID,
				"image":       image,
			}
			f.attachPodID(entry, status.ContainerID, status.PodID)
			result = append(result, entry)
		}
	}
	if suppressedManaged > 0 {
		logging.LogDebug(runtimeAPIModuleName, fmt.Sprintf("suppressed %d stale managed runtime entries", suppressedManaged))
	}

	for _, item := range localByUUID {
		if item.IsGone() {
			continue
		}
		state := strings.TrimSpace(item.RuntimeState)
		if state == "" {
			state = strings.TrimSpace(item.State)
		}
		entry := map[string]any{
			"uuid":        item.LocalUUID,
			"name":        item.MicroserviceName,
			"application": item.ApplicationName,
			"source":      strings.TrimSpace(item.SourceName),
			"type":        "local",
			"state":       state,
			"containerId": strings.TrimSpace(item.ContainerID),
			"image":       strings.TrimSpace(item.ImageName),
		}
		if entry["source"] == "" {
			entry["source"] = "local-cli"
		}
		f.attachPodID(entry, item.ContainerID, "")
		result = append(result, entry)
	}

	if hasControlPlane {
		if entry := controlPlaneRuntimeListEntry(controlPlane); entry != nil {
			result = append(result, entry)
		}
	}
	slices.SortFunc(result, func(a, b map[string]any) int {
		uuidA, ok := a["uuid"].(string)
		if !ok {
			uuidA = ""
		}
		uuidB, ok := b["uuid"].(string)
		if !ok {
			uuidB = ""
		}
		return cmp.Compare(uuidA, uuidB)
	})
	return result
}

// GetRuntimeMicroservice returns one process-manager tracked microservice.
func (f *Facade) GetRuntimeMicroservice(id string) (map[string]any, error) {
	uuid, err := f.ResolveMicroserviceID(id)
	if err != nil {
		return nil, err
	}
	if item, ok := f.controlPlaneDeploymentRow(); ok && strings.TrimSpace(item.ControllerUUID) == uuid {
		entry := controlPlaneRuntimeListEntry(item)
		if entry == nil {
			return nil, errors.New("control plane deployment not found")
		}
		attachDurabilityInspect(entry, lookupReporterMicroserviceStatus(f.sr, uuid), item.LastError, item.RestartCount)
		entry["raw"] = map[string]any{
			"engineInspect":        f.engineInspectForMicroservice(uuid),
			"engineType":           currentEngineName(f.cfg),
			"inspectSchemaVersion": "v1",
		}
		return entry, nil
	}
	containerInspect := f.engineInspectForMicroservice(uuid)
	if local, localErr := f.db.GetLocalWorkload(uuid); localErr == nil && local != nil {
		state := strings.TrimSpace(local.RuntimeState)
		if state == "" {
			state = strings.TrimSpace(local.State)
		}
		item := map[string]any{
			"uuid":         local.LocalUUID,
			"name":         local.MicroserviceName,
			"application":  local.ApplicationName,
			"source":       local.SourceName,
			"type":         "local",
			"state":        state,
			"containerId":  local.ContainerID,
			"image":        local.ImageName,
			"desiredState": local.DesiredState,
			"runtimeState": local.RuntimeState,
			"manifestYAML": local.ManifestYAML,
			"raw": map[string]any{
				"localDeployment":      local,
				"engineInspect":        containerInspect,
				"engineType":           currentEngineName(f.cfg),
				"inspectSchemaVersion": "v1",
			},
		}
		attachDurabilityInspect(item, lookupReporterMicroserviceStatus(f.sr, uuid), local.LastError, local.RestartCount)
		f.attachPodID(item, local.ContainerID, "")
		modelsCat, knowledgeCat := catalogsFromLocalManifestYAML(local.ManifestYAML)
		attachWorkloadCatalogInspect(item, modelsCat, knowledgeCat, models.ModelSourceLocal, modelcatalog.LookupFromStore(f.db), knowledgecatalog.LookupFromStore(f.db), local.LastError)
		return item, nil
	}
	pmStatus := f.sr.GetProcessManagerStatus()
	if pmStatus == nil {
		return nil, errors.New("process manager status unavailable")
	}
	status := pmStatus.GetMicroserviceStatus(uuid)
	if status == nil || status.Status == models.MicroserviceStateUnknown {
		return nil, errors.New("microservice not found")
	}
	name := ""
	application := ""
	image := ""
	var catalog *models.ModelCatalog
	var knowledge *models.KnowledgeCatalog
	if ms := f.fa.FindLatestMicroserviceByUUID(uuid); ms != nil {
		name = ms.MicroserviceName
		application = ms.ApplicationName
		image = ms.ImageName
		catalog = ms.Models
		knowledge = ms.Knowledge
	}
	storedStatus := ""
	if status.ErrorMessage != nil {
		storedStatus = strings.TrimSpace(*status.ErrorMessage)
	}
	item := map[string]any{
		"uuid":         uuid,
		"name":         name,
		"application":  application,
		"source":       "managed",
		"type":         "managed",
		"state":        strings.ToLower(string(status.Status)),
		"containerId":  status.ContainerID,
		"image":        image,
		"percentage":   status.Percentage,
		"healthStatus": status.HealthStatus,
		"raw": map[string]any{
			"processManager":       status,
			"engineInspect":        containerInspect,
			"engineType":           currentEngineName(f.cfg),
			"inspectSchemaVersion": "v1",
		},
	}
	attachDurabilityInspect(item, status, "", 0)
	f.attachPodID(item, status.ContainerID, status.PodID)
	attachWorkloadCatalogInspect(item, catalog, knowledge, models.ModelSourceManaged, modelcatalog.LookupFromStore(f.db), knowledgecatalog.LookupFromStore(f.db), storedStatus)
	return item, nil
}

func (f *Facade) engineInspectForMicroservice(microserviceUUID string) map[string]any {
	if cont, contErr := processmanager.GetInstance().GetContainerForMicroservice(microserviceUUID); contErr == nil && cont != nil {
		if rawInspect, rawErr := processmanager.GetInstance().InspectContainerRaw(cont.ID); rawErr == nil && rawInspect != nil {
			return rawInspect
		}
		return map[string]any{
			"id":     cont.ID,
			"names":  cont.Names,
			"image":  cont.Image,
			"status": cont.Status,
			"state":  cont.State,
			"labels": cont.Labels,
		}
	}
	return map[string]any{}
}

func currentEngineName(cfg *config.Config) string {
	if cfg == nil {
		return "docker"
	}
	engineName := strings.ToLower(strings.TrimSpace(cfg.ContainerEngine))
	if engineName == "" {
		engineName = "docker"
	}
	return engineName
}

func (f *Facade) attachPodID(entry map[string]any, containerID, statusPodID string) {
	if entry == nil {
		return
	}
	podID := strings.TrimSpace(statusPodID)
	containerID = strings.TrimSpace(containerID)
	if podID == "" {
		sandboxID := ""
		if id, err := processmanager.GetInstance().GetContainerSandboxID(containerID); err == nil {
			sandboxID = id
		}
		podID = models.PodIDForEngine(currentEngineName(f.cfg), containerID, sandboxID)
	}
	if podID != "" {
		entry["podId"] = podID
	}
}

func shouldSuppressManagedRuntimeEntry(
	uuid string,
	status *models.MicroserviceStatus,
	managedByUUID map[string]*models.Microservice,
	localByUUID map[string]*models.LocalDeployedMicroservice,
) bool {
	if uuid == "" {
		return true
	}
	if status == nil {
		return true
	}
	if _, ok := managedByUUID[uuid]; ok {
		return false
	}
	// Local deployments are rendered from local_workloads rows.
	// Suppress process-manager projection for the same UUID to avoid duplicates.
	if _, ok := localByUUID[uuid]; ok {
		return true
	}

	switch status.Status {
	case models.MicroserviceStateDeleted,
		models.MicroserviceStateUnknown,
		models.MicroserviceStateQueued,
		models.MicroserviceStateUpdating,
		models.MicroserviceStateMarkedForDeletion,
		models.MicroserviceStateDeleting:
		return true
	default:
		return false
	}
}

func isValidOCIPlatform(v string) bool {
	parts := strings.Split(strings.TrimSpace(v), "/")
	if len(parts) < 2 || len(parts) > 3 {
		return false
	}
	for _, p := range parts {
		if strings.TrimSpace(p) == "" {
			return false
		}
	}
	return true
}

func humanBytes(size int64) string {
	if size <= 0 {
		return "0 B"
	}
	const unit = 1000.0
	if float64(size) < unit {
		return strconv.FormatInt(size, 10) + " B"
	}

	exp := int(math.Log(float64(size)) / math.Log(unit))
	if exp < 1 {
		exp = 1
	}
	if exp > 4 {
		exp = 4
	}

	prefixes := []string{"KB", "MB", "GB", "TB"}
	value := float64(size) / math.Pow(unit, float64(exp))
	prefix := prefixes[exp-1]

	switch exp {
	case 4, 3: // TB, GB — match Docker image list precision
		return strconv.FormatFloat(value, 'f', 2, 64) + " " + prefix
	case 2: // MB
		if value >= 100 {
			return strconv.FormatFloat(value, 'f', 0, 64) + " " + prefix
		}
		return strconv.FormatFloat(value, 'f', 1, 64) + " " + prefix
	default: // KB
		return strconv.FormatFloat(value, 'f', 1, 64) + " " + prefix
	}
}

// ResolveMicroserviceID finds the one microservice that the selector stands for.
// A UUID wins. Otherwise the selector is Application.Microservice, the name of the
// microservice alone, or the start of a container ID. When these lead to more than
// one microservice, the result is an error and never a guess.
func (f *Facade) ResolveMicroserviceID(selector string) (string, error) {
	return f.resolveMicroserviceID(selector, 1)
}

// minContainerIDToRemove keeps a short name that is wrong or already removed, such as
// "db", from removing the microservice whose container ID starts with it.
const minContainerIDToRemove = 12

func (f *Facade) resolveMicroserviceID(selector string, minContainerID int) (string, error) {
	trimmed := strings.TrimSpace(selector)
	if trimmed == "" {
		return "", errors.New("microservice id is required")
	}

	if f.fa.FindLatestMicroserviceByUUID(trimmed) != nil {
		return trimmed, nil
	}
	if local, err := f.db.GetLocalWorkload(trimmed); err == nil && local != nil {
		return trimmed, nil
	}
	if item, ok := f.controlPlaneDeploymentRow(); ok && strings.TrimSpace(item.ControllerUUID) == trimmed {
		return trimmed, nil
	}

	matches, err := f.microservicesByName(trimmed)
	if err != nil {
		return "", err
	}
	// Only a selector that can be the start of a container ID needs the engine
	// once a name matches.
	if len(matches) == 0 || isHex(trimmed) {
		byContainer, err := microservicesByContainer(trimmed, minContainerID, len(matches) > 0)
		if err != nil {
			return "", err
		}
		matches = append(matches, byContainer...)
	}
	slices.Sort(matches)
	matches = slices.Compact(matches)
	switch len(matches) {
	case 0:
		return "", errMicroserviceNotFound
	case 1:
		return matches[0], nil
	default:
		return "", &ErrAmbiguousMicroserviceSelector{Matches: matches}
	}
}

// microservicesByName returns the UUIDs of the microservices with this name, given
// with or without the application.
func (f *Facade) microservicesByName(selector string) ([]string, error) {
	var matches []string
	add := func(uuid, application, name string) {
		uuid, application, name = strings.TrimSpace(uuid), strings.TrimSpace(application), strings.TrimSpace(name)
		if uuid == "" || name == "" {
			return
		}
		if strings.EqualFold(selector, name) || (application != "" && strings.EqualFold(selector, application+"."+name)) {
			matches = append(matches, uuid)
		}
	}
	for _, ms := range f.fa.GetLatestMicroservices() {
		add(ms.MicroserviceUUID, ms.ApplicationName, ms.MicroserviceName)
	}
	locals, err := f.db.ListLocalWorkloads()
	if err != nil {
		// Without the list, a second microservice with this name would go unnoticed.
		return nil, fmt.Errorf("list local microservices: %w", err)
	}
	for _, item := range locals {
		if item != nil && !item.IsGone() {
			add(item.LocalUUID, item.ApplicationName, item.MicroserviceName)
		}
	}
	if item, ok := f.controlPlaneDeploymentRow(); ok {
		add(item.ControllerUUID, item.Namespace, item.Name)
	}
	return matches, nil
}

// microservicesByContainer returns the UUIDs of the microservices whose container ID
// starts with the selector, if it has at least minContainerID characters. Without one,
// it looks for a container whose microservice Edgelet has no record of any more. A
// container that Edgelet does not manage is an error, unless a name matched already.
func microservicesByContainer(selector string, minContainerID int, nameMatched bool) ([]string, error) {
	containers, err := processmanager.GetInstance().ListAllContainers()
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "not initialized") {
			return nil, nil
		}
		return nil, err
	}
	var ids, matches []string
	leftOver := false
	for i := range containers {
		uuid := microserviceUUIDOfContainer(&containers[i])
		leftOver = leftOver || uuid == selector
		if len(selector) < minContainerID || !strings.HasPrefix(containers[i].ID, selector) {
			continue
		}
		ids = append(ids, containers[i].ID)
		if uuid != "" {
			matches = append(matches, uuid)
		}
	}
	switch {
	case nameMatched:
		return matches, nil
	case len(ids) > 1:
		slices.Sort(ids)
		return nil, &ErrAmbiguousMicroserviceSelector{Matches: ids}
	case len(ids) == 1 && len(matches) == 0:
		return nil, fmt.Errorf("container %s is not mapped to an iofog microservice", ids[0])
	case len(ids) == 0 && leftOver:
		return []string{selector}, nil
	}
	return matches, nil
}

// microserviceUUIDOfContainer returns "" for a container that Edgelet did not create.
func microserviceUUIDOfContainer(cont *engine.Container) string {
	if uuid := workloadmeta.MicroserviceUIDFromLabels(cont.Labels); uuid != "" {
		return uuid
	}
	for _, name := range cont.Names {
		if uuid, ok := strings.CutPrefix(strings.TrimPrefix(name, "/"), utils.EdgeletDockerContainerNamePrefix); ok {
			return uuid
		}
	}
	return ""
}

func isHex(s string) bool {
	return strings.Trim(s, "0123456789abcdef") == ""
}

// refuseDeletingMicroservice keeps start, stop and restart from canceling a removal.
func refuseDeletingMicroservice(local *models.LocalDeployedMicroservice) error {
	if strings.EqualFold(strings.TrimSpace(local.DesiredState), "deleted") {
		return fmt.Errorf("local microservice %q is deleting", strings.TrimSpace(local.MicroserviceName))
	}
	return nil
}

func (f *Facade) StartRuntimeMicroservice(selector string) (string, error) {
	uuid, err := f.ResolveMicroserviceID(selector)
	if err != nil {
		return "", err
	}
	if err := f.guardControlPlaneMicroserviceMutation(uuid, "start"); err != nil {
		return "", err
	}
	if local, localErr := f.db.GetLocalWorkload(uuid); localErr == nil && local != nil {
		if err := refuseDeletingMicroservice(local); err != nil {
			return "", err
		}
		local.DesiredState = "running"
		local.RuntimeState = "starting"
		local.State = local.RuntimeState
		local.LastError = ""
		local.Generation++
		local.LastTransitionAt = time.Now().Unix()
		if err := f.db.UpsertLocalWorkload(local); err != nil {
			return "", err
		}
	}
	if err := processmanager.GetInstance().StartMicroservice(uuid); err != nil {
		return "", err
	}
	if local, localErr := f.db.GetLocalWorkload(uuid); localErr == nil && local != nil {
		local.RuntimeState = "running"
		local.State = local.RuntimeState
		local.LastError = ""
		local.LastTransitionAt = time.Now().Unix()
		_ = f.db.UpsertLocalWorkload(local)
	}
	return uuid, nil
}

func (f *Facade) StopRuntimeMicroservice(selector string) (string, error) {
	uuid, err := f.ResolveMicroserviceID(selector)
	if err != nil {
		return "", err
	}
	if err := f.guardControlPlaneMicroserviceMutation(uuid, "stop"); err != nil {
		return "", err
	}
	if local, localErr := f.db.GetLocalWorkload(uuid); localErr == nil && local != nil {
		if err := refuseDeletingMicroservice(local); err != nil {
			return "", err
		}
		local.DesiredState = "stopped"
		local.RuntimeState = "stopping"
		local.State = local.RuntimeState
		local.LastError = ""
		local.Generation++
		local.LastTransitionAt = time.Now().Unix()
		if err := f.db.UpsertLocalWorkload(local); err != nil {
			return "", err
		}
	}
	if err := processmanager.GetInstance().StopMicroservice(uuid); err != nil {
		return "", err
	}
	return uuid, nil
}

func (f *Facade) KillRuntimeMicroservice(selector string) (string, error) {
	uuid, err := f.ResolveMicroserviceID(selector)
	if err != nil {
		return "", err
	}
	if err := f.guardControlPlaneMicroserviceMutation(uuid, "kill"); err != nil {
		return "", err
	}
	if err := processmanager.GetInstance().KillMicroservice(uuid); err != nil {
		return "", err
	}
	return uuid, nil
}

func (f *Facade) RestartRuntimeMicroservice(selector string) (string, error) {
	uuid, err := f.ResolveMicroserviceID(selector)
	if err != nil {
		return "", err
	}
	if err := f.guardControlPlaneMicroserviceMutation(uuid, "restart"); err != nil {
		return "", err
	}
	if local, localErr := f.db.GetLocalWorkload(uuid); localErr == nil && local != nil {
		if err := refuseDeletingMicroservice(local); err != nil {
			return "", err
		}
		local.DesiredState = "running"
		local.RuntimeState = "restarting"
		local.State = local.RuntimeState
		local.LastError = ""
		local.RestartCount++
		local.Generation++
		local.LastTransitionAt = time.Now().Unix()
		if err := f.db.UpsertLocalWorkload(local); err != nil {
			return "", err
		}
	}
	if err := processmanager.GetInstance().RestartMicroservice(uuid); err != nil {
		return "", err
	}
	if local, localErr := f.db.GetLocalWorkload(uuid); localErr == nil && local != nil {
		local.RuntimeState = "running"
		local.State = local.RuntimeState
		local.LastError = ""
		local.LastTransitionAt = time.Now().Unix()
		_ = f.db.UpsertLocalWorkload(local)
	}
	return uuid, nil
}

// removeLocalMicroservice removes the container of a local microservice. Tests replace it.
var removeLocalMicroservice = func(uuid, containerID string) error {
	return processmanager.GetInstance().RemoveLocalMicroservice(uuid, containerID)
}

func (f *Facade) removeLocalWorkloadRecord(local *models.LocalDeployedMicroservice, cleanup bool) (string, error) {
	uuid := strings.TrimSpace(local.LocalUUID)
	nowSec := time.Now().Unix()
	local.DesiredState = "deleted"
	local.RuntimeState = "deleting"
	local.State = local.RuntimeState
	local.LastTransitionAt = nowSec
	local.DeletedAt = &nowSec
	// A reconcile that is running now must not write the previous state back.
	local.Generation++
	if err := f.db.UpsertLocalWorkload(local); err != nil {
		return "", err
	}
	if cleanup {
		if err := f.db.AddPersistentVolumeCleanupUUID(uuid); err != nil {
			return "", err
		}
	}
	if err := removeLocalMicroservice(uuid, local.ContainerID); err != nil {
		// Keep the record, so that the next reconcile tries again.
		local.LastError = err.Error()
		if storeErr := f.db.UpsertLocalWorkload(local); storeErr != nil {
			err = errors.Join(err, storeErr)
		}
		processmanager.GetInstance().MarkReconcile(uuid)
		logging.LogWarn(runtimeAPIModuleName, fmt.Sprintf("remove container of local microservice %s: %v", uuid, err))
		return "", fmt.Errorf("container of microservice %s is not removed yet, Edgelet will try again: %w", uuid, err)
	}
	disk := ""
	if f.cfg != nil {
		disk = f.cfg.DiskDirectory
	}
	_ = modelcatalog.Release(disk, f.db, uuid)
	if err := f.db.DeleteLocalWorkload(uuid); err != nil {
		return "", err
	}
	processmanager.GetInstance().MarkReconcile(uuid)
	return uuid, nil
}

func (f *Facade) RemoveRuntimeMicroservice(selector string) (string, error) {
	return f.RemoveRuntimeMicroserviceWithCleanup(selector, false)
}

// RemoveRuntimeMicroserviceWithCleanup removes a microservice. Persistent
// VOLUME data is retained. cleanup records a reserved bit for later explicit
// orphan prune and does not delete files or start a sweeper.
func (f *Facade) RemoveRuntimeMicroserviceWithCleanup(selector string, cleanup bool) (string, error) {
	trimmed := strings.TrimSpace(selector)
	if trimmed == "" {
		return "", errors.New("microservice id is required")
	}
	if local, localErr := f.db.GetLocalWorkload(trimmed); localErr == nil && local != nil {
		if err := f.guardControlPlaneMicroserviceMutation(trimmed, "rm"); err != nil {
			return "", err
		}
		return f.removeLocalWorkloadRecord(local, cleanup)
	}
	uuid, err := f.resolveMicroserviceID(selector, minContainerIDToRemove)
	if err != nil {
		return "", err
	}
	if err := f.guardControlPlaneMicroserviceMutation(uuid, "rm"); err != nil {
		return "", err
	}
	if local, localErr := f.db.GetLocalWorkload(uuid); localErr == nil && local != nil {
		return f.removeLocalWorkloadRecord(local, cleanup)
	}
	if err := processmanager.GetInstance().RemoveMicroservice(uuid); err != nil {
		return "", err
	}
	if cleanup {
		if err := f.db.AddPersistentVolumeCleanupUUID(uuid); err != nil {
			return "", err
		}
	}
	return uuid, nil
}

func (f *Facade) GetRuntimeMicroserviceLogs(selector string, tailLines int, since, until string) (string, []map[string]any, error) {
	uuid, err := f.ResolveMicroserviceID(selector)
	if err != nil {
		return "", nil, err
	}
	if tailLines <= 0 {
		tailLines = 100
	}
	entries, err := processmanager.GetInstance().TailMicroserviceLogs(uuid, &engine.TailConfig{
		Follow: false,
		Lines:  tailLines,
		Since:  since,
		Until:  until,
	})
	if err != nil {
		return "", nil, err
	}
	return uuid, entries, nil
}

// UpsertLocalDeployment upserts one local deployment record.
func (f *Facade) UpsertLocalDeployment(ms *models.LocalDeployedMicroservice) error {
	if err := f.db.UpsertLocalWorkload(ms); err != nil {
		return err
	}
	if ms != nil {
		processmanager.GetInstance().MarkReconcile(ms.LocalUUID)
	}
	return nil
}

// ListLocalDeployments lists local deployment records.
func (f *Facade) ListLocalDeployments() ([]*models.LocalDeployedMicroservice, error) {
	return f.db.ListLocalWorkloads()
}

// GetLocalDeployment gets local deployment by id.
func (f *Facade) GetLocalDeployment(id string) (*models.LocalDeployedMicroservice, error) {
	return f.db.GetLocalWorkload(id)
}

// DeleteLocalDeployment removes local deployment by id.
func (f *Facade) DeleteLocalDeployment(id string) error {
	if err := f.db.DeleteLocalWorkload(id); err != nil {
		return err
	}
	processmanager.GetInstance().MarkReconcile(id)
	return nil
}

func (f *Facade) ensureRuntimeClassSupported() error {
	if !buildmeta.HasEmbeddedEngine() || !strings.EqualFold(strings.TrimSpace(f.cfg.ContainerEngine), "edgelet") {
		return ErrRuntimeClassUnsupported
	}
	return nil
}

// ParseAndValidateLocalRuntimeClassManifest validates a RuntimeClass manifest.
func (f *Facade) ParseAndValidateLocalRuntimeClassManifest(manifest string) (*models.LocalRuntimeClassManifest, error) {
	if err := f.ensureRuntimeClassSupported(); err != nil {
		return nil, err
	}
	doc := &models.LocalRuntimeClassManifest{}
	dec := yaml.NewDecoder(bytes.NewReader([]byte(manifest)))
	dec.KnownFields(true)
	if err := dec.Decode(doc); err != nil {
		return nil, fmt.Errorf("invalid runtimeclass manifest YAML: %w", err)
	}
	if err := doc.Validate(); err != nil {
		return nil, err
	}
	if err := f.rejectLocalApplyForManagedRuntimeClass(doc.Metadata.Name); err != nil {
		return nil, err
	}
	return doc, nil
}

// ApplyLocalRuntimeClassManifest validates and stores a RuntimeClass manifest.
func (f *Facade) ApplyLocalRuntimeClassManifest(manifest string, dryRun bool) (*models.LocalRuntimeClass, error) {
	doc, err := f.ParseAndValidateLocalRuntimeClassManifest(manifest)
	if err != nil {
		return nil, err
	}
	item := &models.LocalRuntimeClass{
		Name:    doc.Metadata.Name,
		Handler: doc.Handler,
		Source:  models.RuntimeClassSourceLocal,
	}
	item.Normalize()
	if dryRun {
		return item, nil
	}
	if _, getErr := f.db.GetLocalRuntimeClass(item.Name); getErr != nil && !errors.Is(getErr, sql.ErrNoRows) {
		return nil, wrapRuntimeClassOperationError(RuntimeClassStageWriteConfig, fmt.Errorf("failed to read existing runtimeclass %s: %w", item.Name, getErr))
	}
	if err := f.db.UpsertLocalRuntimeClass(item); err != nil {
		return nil, wrapRuntimeClassOperationError(RuntimeClassStageWriteConfig, err)
	}
	return item, nil
}

// ApplyControllerRuntimeClasses replaces the fleet-desired RuntimeClass snapshot
// and applies it on the edgelet engine. Catalog handlers stay on the existing
// metadata persist path and do not bounce the data plane.
func (f *Facade) ApplyControllerRuntimeClasses(items []*models.ControllerRuntimeClass) error {
	if f == nil || f.db == nil {
		return errors.New("runtime facade is not initialized")
	}
	if err := f.db.SaveControllerRuntimeClasses(items); err != nil {
		return wrapRuntimeClassOperationError(RuntimeClassStageWriteConfig, err)
	}
	return fieldagent.ApplyDesiredRuntimeClasses(f.cfg, items)
}

func (f *Facade) rejectLocalApplyForManagedRuntimeClass(name string) error {
	if f == nil || f.db == nil || strings.TrimSpace(name) == "" {
		return nil
	}
	if strings.TrimSpace(config.GetInstance().IOFogUUID) == "" {
		return nil
	}
	managed, err := f.db.IsManagedFleetRuntimeClass(name, true)
	if err != nil {
		return wrapRuntimeClassOperationError(RuntimeClassStageWriteConfig, err)
	}
	if managed {
		return &ErrRuntimeClassManagedName{Name: name}
	}
	existing, err := f.db.GetLocalRuntimeClass(name)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return wrapRuntimeClassOperationError(RuntimeClassStageWriteConfig, err)
	}
	if existing != nil && existing.Source == models.RuntimeClassSourceManaged {
		return &ErrRuntimeClassManagedName{Name: name}
	}
	return nil
}

// ListRuntimeClasses returns persisted RuntimeClass entries.
func (f *Facade) ListRuntimeClasses() ([]*models.LocalRuntimeClass, error) {
	if err := f.ensureRuntimeClassSupported(); err != nil {
		return nil, err
	}
	return f.db.ListLocalRuntimeClasses()
}

// GetRuntimeClass returns one RuntimeClass entry by name.
func (f *Facade) GetRuntimeClass(name string) (*models.LocalRuntimeClass, error) {
	if err := f.ensureRuntimeClassSupported(); err != nil {
		return nil, err
	}
	return f.db.GetLocalRuntimeClass(name)
}

// ValidateRuntimeClassDelete validates whether one RuntimeClass can be deleted.
func (f *Facade) ValidateRuntimeClassDelete(name string) (*models.LocalRuntimeClass, error) {
	if err := f.ensureRuntimeClassSupported(); err != nil {
		return nil, err
	}
	normalizedName := strings.TrimSpace(strings.ToLower(name))
	if isReservedRuntimeName(normalizedName) {
		return nil, &ErrReservedRuntimeClassDelete{Name: normalizedName}
	}
	existing, err := f.db.GetLocalRuntimeClass(normalizedName)
	if err != nil {
		return nil, err
	}
	if err := f.ensureRuntimeClassNotInUse(existing); err != nil {
		return nil, err
	}
	return existing, nil
}

// DeleteRuntimeClass removes one RuntimeClass entry by name.
func (f *Facade) DeleteRuntimeClass(name string) error {
	_, err := f.ValidateRuntimeClassDelete(name)
	if err != nil {
		return err
	}
	if err := f.db.DeleteLocalRuntimeClass(name); err != nil {
		return wrapRuntimeClassOperationError(RuntimeClassStageWriteConfig, err)
	}
	return nil
}

func isReservedRuntimeName(name string) bool {
	return models.IsReservedRuntimeClassName(name)
}

func (f *Facade) ensureRuntimeClassNotInUse(item *models.LocalRuntimeClass) error {
	if item == nil {
		return nil
	}
	locals, err := f.db.ListLocalWorkloads()
	if err != nil {
		return fmt.Errorf("failed to list local deployments while checking runtimeclass delete: %w", err)
	}
	controller, err := f.db.LoadControllerMicroservices()
	if err != nil {
		return fmt.Errorf("failed to list controller microservices while checking runtimeclass delete: %w", err)
	}
	blockingUUIDs := models.RuntimeClassBlockingUUIDs(item, locals, controller)
	if len(blockingUUIDs) == 0 {
		return nil
	}
	runtimeNames := []string{strings.TrimSpace(item.RuntimeName), strings.TrimSpace(item.Name)}
	return &ErrRuntimeClassInUse{
		Name:                      item.Name,
		RuntimeNames:              sortedUniqueNonEmpty(runtimeNames),
		BlockingMicroserviceUuids: blockingUUIDs,
	}
}

func sortedUniqueNonEmpty(items []string) []string {
	set := make(map[string]struct{}, len(items))
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		set[item] = struct{}{}
	}
	result := make([]string, 0, len(set))
	for item := range set {
		result = append(result, item)
	}
	slices.Sort(result)
	return result
}

// ParseAndValidateLocalManifest validates a local deploy manifest.
func (f *Facade) ParseAndValidateLocalManifest(manifest string) (*models.LocalDeployManifest, error) {
	doc := &models.LocalDeployManifest{}
	dec := yaml.NewDecoder(bytes.NewReader([]byte(manifest)))
	dec.KnownFields(true)
	if err := dec.Decode(doc); err != nil {
		return nil, fmt.Errorf("invalid manifest YAML: %w", err)
	}
	if err := doc.Validate(); err != nil {
		return nil, err
	}
	return doc, nil
}

// ApplyLocalManifest validates and persists local deployment metadata.
func (f *Facade) ApplyLocalManifest(manifest, sourceName string, dryRun bool, progress DeployProgressCallback) (string, *models.LocalDeployManifest, error) {
	emitDeployProgress(progress, DeployStageParsing, "validating manifest")
	doc, err := f.ParseAndValidateLocalManifest(manifest)
	if err != nil {
		logging.LogWarn(runtimeAPIModuleName, fmt.Sprintf("local deploy manifest validation failed: %v", err))
		return "", nil, err
	}
	if f.db != nil && f.db.Conn() != nil && doc.Spec.Models.HasItems() {
		if err := doc.ValidateCatalogApply(modelcatalog.LookupFromStore(f.db)); err != nil {
			logging.LogWarn(runtimeAPIModuleName, fmt.Sprintf("local deploy catalog validation failed: %v", err))
			return "", nil, err
		}
	}
	if f.db != nil && f.db.Conn() != nil && doc.Spec.Knowledge.HasItems() {
		if err := doc.ValidateKnowledgeCatalogApply(knowledgecatalog.LookupFromStore(f.db)); err != nil {
			logging.LogWarn(runtimeAPIModuleName, fmt.Sprintf("local deploy knowledge catalog validation failed: %v", err))
			return "", nil, err
		}
	}
	var existing *models.LocalDeployedMicroservice
	deploymentID := uuid.NewString()
	if f.db.Conn() != nil {
		existingItems, findErr := f.db.FindLocalWorkloadsByAppAndName(workloadmeta.LocalDeployApplicationName, doc.Metadata.Name)
		if findErr != nil {
			return "", nil, fmt.Errorf("failed to resolve existing local deployment: %w", findErr)
		}
		live := make([]*models.LocalDeployedMicroservice, 0, len(existingItems))
		var deleting *models.LocalDeployedMicroservice
		for _, item := range existingItems {
			if item == nil || item.IsGone() {
				continue
			}
			if item.IsDeleting() {
				deleting = item
				continue
			}
			live = append(live, item)
		}
		if deleting != nil && len(live) == 0 {
			return "", nil, fmt.Errorf("local microservice %q is deleting", strings.TrimSpace(doc.Metadata.Name))
		}
		if len(live) > 1 {
			matches := make([]string, 0, len(live))
			for _, item := range live {
				if id := strings.TrimSpace(item.LocalUUID); id != "" {
					matches = append(matches, id)
				}
			}
			slices.Sort(matches)
			return "", nil, &ErrAmbiguousMicroserviceSelector{Matches: matches}
		}
		if len(live) == 1 {
			existing = live[0]
			if existing != nil && strings.TrimSpace(existing.LocalUUID) != "" {
				deploymentID = strings.TrimSpace(existing.LocalUUID)
			}
		}
	}
	mode := "create"
	if existing != nil {
		mode = "patch"
	}
	logging.LogInfo(
		runtimeAPIModuleName,
		fmt.Sprintf("local deploy start deploymentId=%s source=%s name=%s mode=%s", deploymentID, strings.TrimSpace(sourceName), strings.TrimSpace(doc.Metadata.Name), mode),
	)
	if dryRun {
		emitDeployProgress(progress, DeployStageDone, "dry-run completed")
		logging.LogInfo(runtimeAPIModuleName, fmt.Sprintf("local deploy dry-run completed deploymentId=%s name=%s mode=%s", deploymentID, strings.TrimSpace(doc.Metadata.Name), mode))
		return deploymentID, doc, nil
	}
	if sourceName == "" {
		sourceName = "local-cli"
	}
	image := doc.ManifestImage()
	localMS := manifestToMicroservice(doc, deploymentID, image)
	registry := models.NewRegistry(2, "from_cache", true, "", "", "")
	if doc.Spec.Registry != nil {
		regID := *doc.Spec.Registry
		if regID <= 0 {
			logging.LogWarn(runtimeAPIModuleName, fmt.Sprintf("local deploy invalid registry id deploymentId=%s registryId=%d", deploymentID, regID))
			return "", nil, fmt.Errorf("invalid registry id %d", regID)
		}
		reg, regErr := f.db.GetLocalRegistry(regID)
		if regErr != nil || reg == nil {
			logging.LogWarn(runtimeAPIModuleName, fmt.Sprintf("local deploy missing registry deploymentId=%s registryId=%d", deploymentID, regID))
			return "", nil, fmt.Errorf("invalid registry id %d", regID)
		}
		if typeErr := models.RequireOCIForImagePull(reg); typeErr != nil {
			logging.LogWarn(runtimeAPIModuleName, fmt.Sprintf("local deploy registry type rejected deploymentId=%s registryId=%d err=%v", deploymentID, regID, typeErr))
			return "", nil, typeErr
		}
		registry = reg
		localMS.RegistryID = reg.ID
	}
	unlock, err := processmanager.GetInstance().LockReplacement(deploymentID)
	if err != nil {
		return "", nil, err
	}
	defer unlock()
	if existing != nil {
		// A restart that has just ended can have replaced the container.
		if stored, storeErr := f.db.GetLocalWorkload(deploymentID); storeErr == nil && stored != nil {
			existing = stored
		}
	}
	keepContainer := existing != nil && strings.TrimSpace(existing.ContainerID) != "" &&
		!localDeployNeedsContainerRecreate(existing, localMS, deploymentID)
	nextGeneration := int64(1)
	restartCount := 0
	if existing != nil {
		nextGeneration = existing.Generation + 1
		restartCount = existing.RestartCount
	}
	localItem := &models.LocalDeployedMicroservice{
		LocalUUID:          deploymentID,
		ApplicationName:    workloadmeta.LocalDeployApplicationName,
		MicroserviceName:   doc.Metadata.Name,
		SourceName:         sourceName,
		ManifestYAML:       manifest,
		ImageName:          image,
		State:              "starting",
		DesiredState:       "running",
		RuntimeState:       "starting",
		LastError:          "",
		RestartCount:       restartCount,
		LastTransitionAt:   time.Now().Unix(),
		Generation:         nextGeneration,
		ObservedGeneration: 0,
	}
	// persist stores the deployment. A removal that began in the meantime wins.
	persist := func() error {
		pm := processmanager.GetInstance()
		if !pm.LocalMicroserviceRemovalRequested(deploymentID) {
			if err := f.UpsertLocalDeployment(localItem); err != nil {
				return err
			}
			if !pm.LocalMicroserviceRemovalRequested(deploymentID) {
				return nil
			}
		}
		pm.FinishLocalMicroserviceRemoval(localItem, localItem.ContainerID)
		return fmt.Errorf("local microservice %q: %w", strings.TrimSpace(doc.Metadata.Name), processmanager.ErrLocalMicroserviceRemoved)
	}
	if keepContainer {
		localItem.ContainerID = strings.TrimSpace(existing.ContainerID)
		localItem.State = "running"
		localItem.RuntimeState = "running"
		localItem.ObservedGeneration = localItem.Generation
		emitDeployProgress(progress, DeployStagePersisting, "saving deployment metadata")
		if err := persist(); err != nil {
			logging.LogWarn(runtimeAPIModuleName, fmt.Sprintf("local deploy persist initial failed deploymentId=%s err=%v", deploymentID, err))
			return "", nil, err
		}
		if f.db != nil && f.db.Conn() != nil {
			disk, _ := f.liveDiskPolicy()
			if _, prepErr := modelcatalog.Prepare(disk, f.db, localMS, models.ModelSourceLocal, false); prepErr != nil {
				logging.LogWarn(runtimeAPIModuleName, fmt.Sprintf("local deploy catalog refresh failed deploymentId=%s err=%v", deploymentID, prepErr))
			}
			if _, prepErr := knowledgecatalog.Prepare(disk, f.db, localMS, models.KnowledgeSourceLocal, false); prepErr != nil {
				logging.LogWarn(runtimeAPIModuleName, fmt.Sprintf("local deploy knowledge catalog refresh failed deploymentId=%s err=%v", deploymentID, prepErr))
			}
		}
		emitDeployProgress(progress, DeployStageDone, "deployment completed")
		logging.LogInfo(runtimeAPIModuleName, fmt.Sprintf("local deploy updated catalog without recreate deploymentId=%s containerId=%s", deploymentID, localItem.ContainerID))
		return deploymentID, doc, nil
	}
	// Record the new generation before removing the container. A delete wake
	// must see this apply as in flight and must not launch the previous spec.
	localItem.LastStartAttemptAt = time.Now().Unix()
	emitDeployProgress(progress, DeployStagePersisting, "saving deployment metadata")
	if err := persist(); err != nil {
		logging.LogWarn(runtimeAPIModuleName, fmt.Sprintf("local deploy persist initial failed deploymentId=%s err=%v", deploymentID, err))
		return "", nil, err
	}
	if existing != nil && strings.TrimSpace(existing.ContainerID) != "" {
		if removeErr := processmanager.GetInstance().RemoveContainerByContainerID(strings.TrimSpace(existing.ContainerID)); removeErr != nil {
			logging.LogWarn(
				runtimeAPIModuleName,
				fmt.Sprintf("local deploy patch remove previous container failed deploymentId=%s previousContainerId=%s err=%v", deploymentID, strings.TrimSpace(existing.ContainerID), removeErr),
			)
			return "", nil, fmt.Errorf("failed to remove previous local runtime for %s: %w", deploymentID, removeErr)
		}
	}
	hostIP := network.GetInstance().GetCurrentIPAddress()

	localItem.LastStartAttemptAt = time.Now().Unix()
	if err := persist(); err != nil {
		logging.LogWarn(runtimeAPIModuleName, fmt.Sprintf("local deploy persist start attempt failed deploymentId=%s err=%v", deploymentID, err))
		return "", nil, err
	}

	containerID, launchErr := processmanager.GetInstance().LaunchLocalMicroserviceWithProgress(localMS, registry, hostIP, func(stage string, message string) {
		emitDeployProgress(progress, stage, message)
	})
	if launchErr != nil {
		if errors.Is(launchErr, modelcatalog.ErrWaiting) {
			localItem.State = "queued"
			localItem.RuntimeState = "queued"
			localItem.LastError = models.CatalogWaitingMessage
			localItem.LastTransitionAt = time.Now().Unix()
			emitDeployProgress(progress, DeployStagePersisting, "waiting for model download")
			if err := persist(); errors.Is(err, processmanager.ErrLocalMicroserviceRemoved) {
				return "", nil, err
			}
			logging.LogInfo(runtimeAPIModuleName, fmt.Sprintf("local deploy queued for model download deploymentId=%s name=%s", deploymentID, strings.TrimSpace(doc.Metadata.Name)))
			return deploymentID, doc, nil
		}
		localItem.State = "failed"
		if errors.Is(launchErr, engine.ErrReconcilePaused) {
			localItem.State = "queued"
		}
		localItem.RuntimeState = localItem.State
		localItem.LastError = launchErr.Error()
		localItem.LastTransitionAt = time.Now().Unix()
		emitDeployProgress(progress, DeployStagePersisting, "saving failed deployment state")
		_ = persist()
		logging.LogWarn(runtimeAPIModuleName, fmt.Sprintf("local deploy runtime launch failed deploymentId=%s name=%s err=%v", deploymentID, strings.TrimSpace(doc.Metadata.Name), launchErr))
		return "", nil, launchErr
	}
	localItem.ContainerID = containerID
	localItem.State = "running"
	localItem.RuntimeState = "running"
	localItem.ObservedGeneration = localItem.Generation
	localItem.LastError = ""
	localItem.LastTransitionAt = time.Now().Unix()
	emitDeployProgress(progress, DeployStagePersisting, "saving running deployment state")
	if err := persist(); err != nil {
		if errors.Is(err, processmanager.ErrLocalMicroserviceRemoved) {
			return "", nil, err
		}
		if container, lookupErr := processmanager.GetInstance().GetContainerByID(containerID); lookupErr == nil && container != nil {
			localItem.ContainerID = container.ID
			localItem.State = "running"
			if retryErr := persist(); retryErr == nil {
				emitDeployProgress(progress, DeployStageDone, "deployment completed")
				logging.LogInfo(runtimeAPIModuleName, fmt.Sprintf("local deploy completed deploymentId=%s containerId=%s", deploymentID, containerID))
				return deploymentID, doc, nil
			}
		}
		logging.LogWarn(runtimeAPIModuleName, fmt.Sprintf("local deploy runtime started but persist failed deploymentId=%s containerId=%s err=%v", deploymentID, containerID, err))
		return "", nil, fmt.Errorf("runtime started (containerId=%s) but persistence failed: %w", containerID, err)
	}
	emitDeployProgress(progress, DeployStageDone, "deployment completed")
	logging.LogInfo(runtimeAPIModuleName, fmt.Sprintf("local deploy completed deploymentId=%s containerId=%s", deploymentID, containerID))
	return deploymentID, doc, nil
}

// ParseAndValidateLocalRegistryManifest validates a local registry manifest.
func (f *Facade) ParseAndValidateLocalRegistryManifest(manifest string) (*models.LocalRegistryManifest, error) {
	doc := &models.LocalRegistryManifest{}
	dec := yaml.NewDecoder(bytes.NewReader([]byte(manifest)))
	dec.KnownFields(true)
	if err := dec.Decode(doc); err != nil {
		return nil, fmt.Errorf("invalid registry manifest YAML: %w", err)
	}
	if err := doc.Validate(); err != nil {
		return nil, err
	}
	return doc, nil
}

// ApplyLocalRegistryManifest validates and stores a registry manifest.
// spec.id set → upsert that id; omitted → NextLocalRegistryID(). Built-in
// ids cannot be edited. Collision on (type, url) for an existing id is a
// validate error.
func (f *Facade) ApplyLocalRegistryManifest(manifest string, dryRun bool) (*models.Registry, error) {
	doc, err := f.ParseAndValidateLocalRegistryManifest(manifest)
	if err != nil {
		return nil, err
	}
	registryID := doc.Spec.ID
	if registryID <= 0 {
		registryID, err = f.nextLocalRegistryID()
		if err != nil {
			return nil, err
		}
	}
	if models.IsBuiltInLocalRegistryID(registryID) {
		return nil, fmt.Errorf("default registry %d cannot be edited", registryID)
	}
	reg := doc.ToRegistry(registryID)
	if err := f.db.CheckLocalRegistryCollision(reg); err != nil {
		return nil, err
	}
	if dryRun {
		return reg, nil
	}
	if err := f.db.UpsertLocalRegistry(reg); err != nil {
		return nil, err
	}
	if err := f.db.EnsureDefaultLocalRegistries(); err != nil {
		return nil, err
	}
	return reg, nil
}

func (f *Facade) nextLocalRegistryID() (int, error) {
	if err := f.db.EnsureDefaultLocalRegistries(); err != nil {
		return 0, err
	}
	return f.db.NextLocalRegistryID()
}

// ListRegistries returns persisted registry entries with defaults guaranteed.
func (f *Facade) ListRegistries() ([]*models.Registry, error) {
	if err := f.db.EnsureDefaultLocalRegistries(); err != nil {
		return nil, err
	}
	return f.db.LoadLocalRegistries()
}

// GetRegistry returns one local registry entry.
func (f *Facade) GetRegistry(id int) (*models.Registry, error) {
	return f.db.GetLocalRegistry(id)
}

// DeleteRegistry removes one local registry entry.
func (f *Facade) DeleteRegistry(id int) error {
	if models.IsBuiltInLocalRegistryID(id) {
		return fmt.Errorf("default registry %d cannot be removed", id)
	}
	return f.db.DeleteLocalRegistry(id)
}
func manifestToMicroservice(doc *models.LocalDeployManifest, deploymentID, image string) *models.Microservice {
	return models.BuildMicroserviceFromLocalManifest(doc, deploymentID, image)
}

func localDeployNeedsContainerRecreate(existing *models.LocalDeployedMicroservice, next *models.Microservice, deploymentID string) bool {
	if existing == nil || next == nil || strings.TrimSpace(existing.ManifestYAML) == "" {
		return true
	}
	prevDoc := &models.LocalDeployManifest{}
	if err := yaml.Unmarshal([]byte(existing.ManifestYAML), prevDoc); err != nil {
		return true
	}
	prev := models.BuildMicroserviceFromLocalManifest(prevDoc, deploymentID, prevDoc.ManifestImage())
	return models.LocalDeployNeedsRecreate(prev, next)
}
