package volumemount

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/config"
	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/statusreporter"
	"github.com/eclipse-iofog/edgelet/internal/store"
	"github.com/eclipse-iofog/edgelet/internal/utils/fsutil"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
)

const (
	moduleName          = "VolumeMountManager"
	volumesDir          = "volumes"
	secretsDir          = "secrets"
	configMapsDir       = "configMaps"
	microservicesDir    = "microservices"
	persistentDataDir   = "data"
	persistentSharedDir = "shared"
	dataSymlink         = "..data"

	// Permission modes: internal storage uses 750 (owner+group only); bind-mount
	// targets use 755 for dirs and files, so non-root container processes can read
	// them and run a mounted script, and only the owner can change them.
	internalDirMode   = 0750 // #nosec G301 -- internal volume storage (secrets/configMaps)
	bindMountDirMode  = 0755 // #nosec G301 -- bind-mount targets must be world-traversable for non-root uid
	bindMountFileMode = 0755 // #nosec G306 -- bind-mount files readable and executable by non-root containers
)

// persistentVolumeDirSkip is the set of on-disk trees that survive volume-mount
// clear. Persistent VOLUME data is destroyed only by explicit reclaim.
func persistentVolumeDirSkip() map[string]struct{} {
	return map[string]struct{}{
		persistentDataDir:   {},
		persistentSharedDir: {},
	}
}

// VolumeMountType represents the type of volume mount
// VolumeMountType identifies the kind of volume mount.
//
//nolint:revive // exported API
type VolumeMountType string

const (
	VolumeMountTypeSecret       VolumeMountType = "SECRET"
	VolumeMountTypeConfigMap    VolumeMountType = "CONFIGMAP"
	VolumeMountTypeMicroservice VolumeMountType = "MICROSERVICE"
)

// VolumeMountManager manages volume mounts for microservices
// VolumeMountManager manages volume mount lifecycle.
//
//nolint:revive // exported API
type VolumeMountManager struct {
	baseDirectory string
	mountIndex    map[string]any
	indexLock     sync.RWMutex
	// filesLock serializes creating, updating and copying volume mounts. It can be
	// taken while indexLock is held, never the other way round.
	filesLock     sync.Mutex
	typeCache     map[string]VolumeMountType
	typeCacheLock sync.RWMutex
}

var (
	instance *VolumeMountManager
	once     sync.Once
)

// GetInstance returns the singleton VolumeMountManager instance
func GetInstance() *VolumeMountManager {
	once.Do(func() {
		cfg := config.GetInstance()
		baseDir := filepath.Join(cfg.DiskDirectory, volumesDir)
		instance = &VolumeMountManager{
			baseDirectory: baseDir,
			mountIndex:    make(map[string]any),
			typeCache:     make(map[string]VolumeMountType),
		}
		instance.init()
	})
	return instance
}

// init initializes the volume mount manager
func (vmm *VolumeMountManager) init() {
	logging.LogDebug(moduleName, "Initializing volume mount manager")

	// Create volumes directory; 0750 restricts access to owner+group (internal storage)
	initErr := os.MkdirAll(vmm.baseDirectory, internalDirMode)
	if initErr != nil {
		logging.LogError(moduleName, "Error creating volumes directory", initErr)
		return
	}

	vmm.loadFromStore()

	// Rebuild type cache after loading from store
	vmm.rebuildTypeCache()

	logging.LogInfo(moduleName, "Volume mount manager initialized successfully")
}

// loadFromStore loads the in-memory mount index from controller_volume_mounts SQLite.
// Falls back to an empty mount index if the store is not yet open.
func (vmm *VolumeMountManager) loadFromStore() {
	vmm.indexLock.Lock()
	defer vmm.indexLock.Unlock()

	db := store.GetInstance()
	if db.Conn() == nil {
		logging.LogWarn(moduleName, "SQLite not open during loadFromStore — starting with empty mount index")
		vmm.mountIndex = make(map[string]any)
		return
	}

	records, err := db.LoadAllControllerVolumeMounts()
	if err != nil {
		logging.LogError(moduleName, "Error loading volume mounts from SQLite", err)
		vmm.mountIndex = make(map[string]any)
		return
	}

	vmm.mountIndex = make(map[string]any, len(records))
	for _, rec := range records {
		typeStr := kindToTypeString(rec.Kind)
		entry := map[string]any{
			"name":          rec.Name,
			"type":          typeStr,
			"version":       rec.Version,
			"checksum":      rec.Checksum,
			"data":          rec.Data,
			"microservices": stringsToInterfaceSlice(rec.Microservices),
		}
		vmm.mountIndex[rec.UUID] = entry

		// Restore files that are missing or differ from SQLite, and set current modes
		vmm.rehydrateMainStructureFromRecord(&rec)
		vmm.refreshMicroserviceCopies(&rec)
	}

	logging.LogDebug(moduleName, fmt.Sprintf("Loaded %d volume mounts from SQLite", len(vmm.mountIndex)))
}

// rehydrateMainStructureFromRecord creates the main directory structure on disk from a SQLite record
// when it does not exist (e.g. after agent restart with controller unreachable), and
// rewrites files whose content differs from the record (e.g. after a power loss).
func (vmm *VolumeMountManager) rehydrateMainStructureFromRecord(rec *store.VolumeMountRecord) {
	if len(rec.Data) == 0 {
		return
	}

	vmType := VolumeMountTypeSecret
	if rec.Kind == "CONFIGMAP" {
		vmType = VolumeMountTypeConfigMap
	}

	typeDir := getTypeDirectory(vmType)
	mountPath := filepath.Join(vmm.baseDirectory, typeDir, rec.Name)
	sourceDataLink := filepath.Join(mountPath, dataSymlink)

	if _, err := filepath.EvalSymlinks(sourceDataLink); err == nil {
		repaired, repairErr := repairMountDir(mountPath, rec.Data, dirMode(vmType), fileMode(vmType), contentDiffers)
		if repairErr != nil {
			logging.LogWarn(moduleName, fmt.Sprintf("Repair failed for volume mount %s: %v", rec.Name, repairErr))
		} else if repaired > 0 {
			logging.LogWarn(moduleName, fmt.Sprintf("Restored %d damaged files of volume mount %s", repaired, rec.Name))
		}
		return
	}

	if _, err := vmm.createMainStructureFromData(mountPath, rec.Data, vmType, nil); err != nil {
		logging.LogWarn(moduleName, fmt.Sprintf("Rehydration failed for volume mount %s: %v", rec.Name, err))
		return
	}
	logging.LogDebug(moduleName, fmt.Sprintf("Rehydrated main structure for volume mount: %s", rec.Name))
}

// refreshMicroserviceCopies brings the per-microservice copies of a volume mount to the
// current version, and restores damaged files in copies that have it already. A copy can
// be older when a change did not reach it before Edgelet stopped. A file with other
// content is left alone in a current copy: a container with a writable mount can have
// changed it.
func (vmm *VolumeMountManager) refreshMicroserviceCopies(rec *store.VolumeMountRecord) {
	vmType := VolumeMountTypeSecret
	if rec.Kind == "CONFIGMAP" {
		vmType = VolumeMountTypeConfigMap
	}
	src, err := vmm.currentSource(rec.Name, vmType)
	if err != nil {
		return // the main directory could not be restored, so there is nothing to copy
	}
	for microserviceUUID, mountPath := range vmm.microserviceCopies(rec.Name, vmType) {
		if current, err := os.Readlink(filepath.Join(mountPath, dataSymlink)); err != nil || current != filepath.Base(src) {
			if err := vmm.syncMountDir(mountPath, src, nil); err != nil {
				logging.LogWarn(moduleName, fmt.Sprintf("Error updating volume mount %s for microservice %s: %v", rec.Name, microserviceUUID, err))
			}
			continue
		}
		repaired, err := repairMountDir(mountPath, rec.Data, bindMountDirMode, bindMountFileMode, contentLost)
		if err != nil {
			logging.LogWarn(moduleName, fmt.Sprintf("Repair failed for volume mount %s of microservice %s: %v", rec.Name, microserviceUUID, err))
		} else if repaired > 0 {
			logging.LogWarn(moduleName, fmt.Sprintf("Restored %d damaged files of volume mount %s for microservice %s", repaired, rec.Name, microserviceUUID))
		}
	}
}

// currentSource returns the versioned directory that ..data of a volume mount points at.
func (vmm *VolumeMountManager) currentSource(volumeName string, vmType VolumeMountType) (string, error) {
	return filepath.EvalSymlinks(filepath.Join(vmm.baseDirectory, getTypeDirectory(vmType), volumeName, dataSymlink))
}

// microserviceCopies returns the directories that hold a copy of a volume mount, by
// microservice UUID. It looks on disk, because the list in the index does not know the
// microservices that started before the last start of Edgelet.
func (vmm *VolumeMountManager) microserviceCopies(volumeName string, vmType VolumeMountType) map[string]string {
	if volumeName == "" {
		return nil
	}
	entries, err := os.ReadDir(filepath.Join(vmm.baseDirectory, microservicesDir))
	if err != nil {
		if !os.IsNotExist(err) {
			logging.LogWarn(moduleName, fmt.Sprintf("Error reading microservice volume directories: %v", err))
		}
		return nil
	}
	copies := make(map[string]string)
	for _, entry := range entries {
		mountPath := vmm.getMountPath(entry.Name(), volumeName, vmType)
		if info, err := os.Stat(mountPath); err == nil && info.IsDir() {
			copies[entry.Name()] = mountPath
		}
	}
	return copies
}

func contentDiffers(have []byte, want string) bool { return string(have) != want }

// contentLost reports whether have is want with parts that never reached the disk:
// a power loss leaves those parts cut off at the end or filled with zero bytes.
func contentLost(have []byte, want string) bool {
	if string(have) == want || len(have) > len(want) {
		return false
	}
	for i, b := range have {
		if b != 0 && b != want[i] {
			return false
		}
	}
	return true
}

// repairMountDir compares the files that ..data points at with data (key->base64) and
// rewrites those that are missing or damaged. Files are written in place, so paths
// and inodes that a container has mounted stay valid. It returns the number of
// files written or linked again.
//
// Files that an earlier version wrote also get the current modes. A stricter mode is
// kept, because a container with a writable mount can have set it.
// All access is scoped to mountPath with an os.Root.
func repairMountDir(mountPath string, data map[string]any, dirPerm, filePerm os.FileMode, damaged func(have []byte, want string) bool) (int, error) {
	root, err := os.OpenRoot(mountPath)
	if err != nil {
		return 0, err
	}
	defer func() { _ = root.Close() }()

	version, err := currentVersion(root)
	if os.IsNotExist(err) {
		// Without the link, the next container start copies the files again.
		return 0, root.Remove(dataSymlink)
	}
	if err != nil {
		return 0, err
	}
	if err := restrictMode(root, version, dirPerm); err != nil {
		return 0, err
	}

	repaired := 0
	var errs []error
	for key, value := range data {
		encoded, ok := value.(string)
		if !ok {
			continue
		}
		key, ok = localKey(key)
		if !ok {
			continue
		}
		want, err := decodeBase64(encoded)
		if err != nil {
			continue // logged when the volume mount was created
		}
		done, err := repairMountFile(root, version, key, want, dirPerm, filePerm, damaged)
		if err != nil {
			errs = append(errs, fmt.Errorf("repair %s: %w", key, err))
		}
		if done {
			repaired++
		}
	}
	return repaired, errors.Join(errs...)
}

// localKey returns key as a relative path, and false if it leaves the volume mount or
// starts with "..", which is reserved for ..data and the versioned directories.
func localKey(key string) (string, bool) {
	key = strings.TrimLeft(key, "/")
	name := filepath.Clean(key)
	return name, filepath.IsLocal(key) && name != "." && !strings.HasPrefix(name, "..")
}

// currentVersion returns the name of the versioned directory that ..data points at.
// The error matches os.IsNotExist if that directory is gone.
func currentVersion(root *os.Root) (string, error) {
	version, err := root.Readlink(dataSymlink)
	if err != nil {
		return "", err
	}
	if version != filepath.Base(version) || !strings.HasPrefix(version, "..") || len(version) < 3 {
		return "", fmt.Errorf("unexpected %s target %q", dataSymlink, version)
	}
	info, err := root.Lstat(version)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a directory", version)
	}
	return version, nil
}

// restrictMode limits the mode of a file or directory that others can write to.
func restrictMode(root *os.Root, name string, perm os.FileMode) error {
	const othersWrite = 0o002
	info, err := root.Lstat(name)
	if err != nil || runtime.GOOS == "windows" || info.Mode().Perm()&othersWrite == 0 {
		return err
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return nil
	}
	return root.Chmod(name, info.Mode().Perm()&perm)
}

func repairMountFile(root *os.Root, version, key, want string, dirPerm, filePerm os.FileMode, damaged func(have []byte, want string) bool) (bool, error) {
	name := filepath.Join(version, key)
	write := false
	switch info, err := root.Lstat(name); {
	case os.IsNotExist(err):
		write = true
	case err != nil:
		return false, err
	case !info.Mode().IsRegular():
		return false, nil // not written by Edgelet
	default:
		have, err := fsutil.ReadRegularFileIn(root, name, int64(len(want))+1) // one more byte shows a longer file
		if err != nil {
			return false, err
		}
		write = damaged(have, want)
		for dir := filepath.Dir(name); dir != version; dir = filepath.Dir(dir) {
			if err := restrictMode(root, dir, dirPerm); err != nil {
				return false, err
			}
		}
		if err := restrictMode(root, name, filePerm); err != nil {
			return false, err
		}
		if write && runtime.GOOS == "windows" {
			_ = root.Chmod(name, 0600) // Edgelet makes files read-only there
		}
	}
	if write {
		if err := root.MkdirAll(filepath.Dir(name), dirPerm); err != nil {
			return false, err
		}
		if err := fsutil.WriteFileIn(root, name, []byte(want), filePerm); err != nil {
			return false, err
		}
	}

	if _, err := root.Lstat(key); !os.IsNotExist(err) {
		return write, err
	}
	if err := root.MkdirAll(filepath.Dir(key), bindMountDirMode); err != nil { // #nosec G301 -- bind-mount targets must be world-traversable for non-root uid
		return write, err
	}
	if err := root.Symlink(buildRelativeDataTarget(filepath.ToSlash(key)), key); err != nil {
		return write, err
	}
	return true, fsutil.SyncDirIn(root, filepath.Dir(key))
}

// persistToStore persists the entire in-memory mount index to SQLite atomically.
func (vmm *VolumeMountManager) persistToStore() {
	db := store.GetInstance()
	if db.Conn() == nil {
		logging.LogWarn(moduleName, "SQLite not open during persistToStore — skipping")
		return
	}

	records := make([]store.VolumeMountRecord, 0, len(vmm.mountIndex))
	for uuid, mountDataValue := range vmm.mountIndex {
		mountData, ok := mountDataValue.(map[string]any)
		if !ok {
			continue
		}
		name, ok := mountData["name"].(string)
		if !ok {
			name = ""
		}
		typeStr, ok := mountData["type"].(string)
		if !ok {
			typeStr = ""
		}
		version, ok := mountData["version"].(float64)
		if !ok {
			version = 0
		}
		checksum, ok := mountData["checksum"].(string)
		if !ok {
			checksum = ""
		}

		var msSlice []string
		if msRaw, ok := mountData["microservices"].([]any); ok {
			for _, v := range msRaw {
				if s, ok := v.(string); ok {
					msSlice = append(msSlice, s)
				}
			}
		}
		if msSlice == nil {
			msSlice = []string{}
		}

		var dataMap map[string]any
		if d, ok := mountData["data"].(map[string]any); ok {
			dataMap = d
		}
		if dataMap == nil {
			dataMap = map[string]any{}
		}

		records = append(records, store.VolumeMountRecord{
			UUID:          uuid,
			Name:          name,
			Kind:          typeStringToKind(typeStr),
			Version:       version,
			Checksum:      checksum,
			Microservices: msSlice,
			Data:          dataMap,
		})
	}

	if err := db.ReplaceAllControllerVolumeMounts(records); err != nil {
		logging.LogError(moduleName, "Error saving volume mounts to SQLite", err)
	}

	activeMounts := int64(len(vmm.mountIndex))
	statusreporter.GetInstance().UpdateVolumeMountManagerStatus(activeMounts, time.Now().UnixMilli())
}

// checksum computes SHA256 checksum of a string
func (vmm *VolumeMountManager) checksum(data string) string {
	h := sha256.New()
	_, _ = h.Write([]byte(data))
	return fmt.Sprintf("%x", h.Sum(nil))
}

// rebuildTypeCache rebuilds the type cache from the mount index
// Acquires indexLock - use rebuildTypeCacheUnsafe if lock is already held
func (vmm *VolumeMountManager) rebuildTypeCache() {
	vmm.indexLock.RLock()
	defer vmm.indexLock.RUnlock()
	vmm.rebuildTypeCacheUnsafe()
}

// rebuildTypeCacheUnsafe rebuilds the type cache without acquiring indexLock
// Caller must hold indexLock (read or write)
func (vmm *VolumeMountManager) rebuildTypeCacheUnsafe() {
	vmm.typeCacheLock.Lock()
	defer vmm.typeCacheLock.Unlock()

	vmm.typeCache = make(map[string]VolumeMountType)

	for _, mountDataValue := range vmm.mountIndex {
		mountData, ok := mountDataValue.(map[string]any)
		if !ok {
			continue
		}

		name, ok := mountData["name"].(string)
		if !ok {
			name = ""
		}
		typeStr, ok := mountData["type"].(string)
		if !ok {
			typeStr = ""
		}

		if name != "" {
			if typeStr == "secret" {
				vmm.typeCache[name] = VolumeMountTypeSecret
			} else {
				vmm.typeCache[name] = VolumeMountTypeConfigMap
			}
		}
	}
}

// GetVolumeMountType gets the volume mount type by name (from cache)
func (vmm *VolumeMountManager) GetVolumeMountType(volumeName string) VolumeMountType {
	vmm.typeCacheLock.RLock()
	defer vmm.typeCacheLock.RUnlock()
	return vmm.typeCache[volumeName]
}

// ProcessVolumeMountChanges processes volume mount changes from controller
// handles errors gracefully
func (vmm *VolumeMountManager) ProcessVolumeMountChanges(volumeMounts []any) {
	// Use defer/recover to catch any panics
	defer func() {
		if r := recover(); r != nil {
			logging.LogError(moduleName, fmt.Sprintf("Panic in ProcessVolumeMountChanges: %v", r), fmt.Errorf("%v", r))
		}
	}()

	vmm.indexLock.Lock()
	defer vmm.indexLock.Unlock()

	logging.LogInfo(moduleName, "Processing volume mount changes")

	// Get existing volume mount UUIDs
	existingUuids := make(map[string]bool)
	for uuid := range vmm.mountIndex {
		existingUuids[uuid] = true
	}

	// Get new volume mount UUIDs
	newUuids := make(map[string]bool)
	volumeMountMap := make(map[string]any)
	for _, vm := range volumeMounts {
		vmMap, ok := vm.(map[string]any)
		if !ok {
			continue
		}
		uuid, ok := vmMap["uuid"].(string)
		if !ok {
			uuid = ""
		}
		if uuid != "" {
			newUuids[uuid] = true
			volumeMountMap[uuid] = vmMap
		}
	}

	// Handle removed volume mounts
	for uuid := range existingUuids {
		if !newUuids[uuid] {
			func() {
				defer func() {
					if r := recover(); r != nil {
						logging.LogError(moduleName, fmt.Sprintf("Panic in deleteVolumeMount(%s): %v", uuid, r), fmt.Errorf("%v", r))
					}
				}()
				vmm.deleteVolumeMount(uuid)
			}()
		}
	}

	// Handle new and updated volume mounts
	for uuid, vmValue := range volumeMountMap {
		vmMap, ok := vmValue.(map[string]any)
		if !ok {
			continue
		}

		func() {
			defer func() {
				if r := recover(); r != nil {
					logging.LogError(moduleName, fmt.Sprintf("Panic processing volume mount %s: %v", uuid, r), fmt.Errorf("%v", r))
				}
			}()

			if existingUuids[uuid] {
				logging.LogDebug(moduleName, fmt.Sprintf("Updating volume mount: %s", uuid))
				vmm.updateVolumeMount(vmMap)
			} else {
				logging.LogDebug(moduleName, fmt.Sprintf("Creating new volume mount: %s", uuid))
				vmm.createVolumeMount(vmMap)
			}
		}()
	}

	// Rebuild type cache after updates (with error handling)
	// Note: We already hold indexLock, so rebuildTypeCacheUnsafe is used
	func() {
		defer func() {
			if r := recover(); r != nil {
				logging.LogError(moduleName, fmt.Sprintf("Panic in rebuildTypeCache: %v", r), fmt.Errorf("%v", r))
			}
		}()
		vmm.rebuildTypeCacheUnsafe() // Use unsafe version since we already hold the lock
	}()

	// Persist updated mount index (with error handling)
	func() {
		defer func() {
			if r := recover(); r != nil {
				logging.LogError(moduleName, fmt.Sprintf("Panic in persistToStore: %v", r), fmt.Errorf("%v", r))
			}
		}()
		vmm.persistToStore()
	}()

	logging.LogInfo(moduleName, "Volume mount changes processed successfully")
}

// Helper functions

// kindToTypeString converts a SQLite Kind value ("SECRET"/"CONFIGMAP") to the
// in-memory type string ("secret"/"configMap") used throughout manager.go.
func kindToTypeString(kind string) string {
	if kind == "CONFIGMAP" {
		return "configMap"
	}
	return "secret"
}

// typeStringToKind converts the in-memory type string to the SQLite Kind value.
func typeStringToKind(typeStr string) string {
	if typeStr == "configMap" {
		return "CONFIGMAP"
	}
	return "SECRET"
}

// stringsToInterfaceSlice converts []string to []any for mountIndex compatibility.
func stringsToInterfaceSlice(ss []string) []any {
	result := make([]any, len(ss))
	for i, s := range ss {
		result[i] = s
	}
	return result
}

func decodeBase64(data string) (string, error) {
	// Remove quotes if present
	data = strings.Trim(data, "\"")
	decoded, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return "", err
	}
	return string(decoded), nil
}

// createVersionedDirectoryName creates a versioned directory name
func createVersionedDirectoryName() string {
	now := time.Now()
	timestamp := now.Format("2006_01_02_15_04_05")
	nanoseconds := now.Nanosecond() % 1_000_000_000
	return fmt.Sprintf("..%s.%09d", timestamp, nanoseconds)
}

// getTypeDirectory gets the directory name for a volume mount type
func getTypeDirectory(vmType VolumeMountType) string {
	if vmType == VolumeMountTypeSecret {
		return secretsDir
	}
	return configMapsDir
}

// parseVolumeMountType parses volume mount type from map
func parseVolumeMountType(vmMap map[string]any) VolumeMountType {
	typeStr, ok := vmMap["type"].(string)
	if !ok {
		typeStr = ""
	}
	if typeStr == "secret" {
		return VolumeMountTypeSecret
	}
	return VolumeMountTypeConfigMap
}

// dirMode returns the directory permission mode for internal volume storage.
// Internal dirs (secrets/, configMaps/, version dirs) use 0750 (owner+group only).
// Bind-mount targets use bindMountDirMode (0755) so non-root containers can traverse.
func dirMode(_ VolumeMountType) os.FileMode {
	return internalDirMode
}

// fileMode returns the file permission mode for the given volume mount type.
// Secrets use 0600 (owner-only), configMaps use 0644 (world-readable).
func fileMode(vmType VolumeMountType) os.FileMode {
	if vmType == VolumeMountTypeSecret {
		return 0600
	}
	return 0644 // #nosec G306 -- configmap files are intentionally world-readable
}

// setFilePermissions sets file permissions based on volume mount type
func setFilePermissions(path string, vmType VolumeMountType) error {
	if runtime.GOOS == "windows" {
		// Windows: set read-only for secrets
		if vmType == VolumeMountTypeSecret {
			return os.Chmod(path, 0400)
		}
		return os.Chmod(path, 0444) // #nosec G302 -- configmap files on Windows are intentionally readable
	}

	// POSIX: secrets get 600, configMaps get 644
	return os.Chmod(path, fileMode(vmType)) // #nosec G302 -- configmap files are intentionally world-readable; secrets get 0600
}

// buildRelativeDataTarget computes the relative symlink target for a nested key path.
// For a key "dir/file", the symlink at mountPath/dir/file must point to ../..data/dir/file.
// For a flat key "mykey", the symlink at mountPath/mykey points to ..data/mykey.
func buildRelativeDataTarget(keyLink string) string {
	depth := strings.Count(keyLink, "/")
	prefix := strings.Repeat("../", depth)
	return prefix + dataSymlink + "/" + keyLink
}

// copyVersionedDir copies the versioned directory src into mountPath and returns once
// the copy is on disk, so that ..data never points at files without content after a
// power loss. A copy that is already there is left over from an interrupted run and is
// replaced.
// dirs: 0755 (world-traversable for non-root containers); files: bindMountFileMode.
// All access is scoped to mountPath with an os.Root.
func copyVersionedDir(src, mountPath string) error {
	root, err := os.OpenRoot(mountPath)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	version := filepath.Base(src)
	if err := root.RemoveAll(version); err != nil {
		return err
	}
	var dirs []string
	err = filepath.WalkDir(src, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relPath, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(version, relPath)
		if entry.IsDir() {
			dirs = append(dirs, target)
			if err := root.Mkdir(target, bindMountDirMode); err != nil { // #nosec G301 -- bind-mount targets must be world-traversable for non-root uid
				return err
			}
			return root.Chmod(target, bindMountDirMode) // #nosec G302 -- independent of the umask
		}
		data, err := os.ReadFile(path) // #nosec G304,G122 -- path is from walking a directory that only Edgelet writes
		if err != nil {
			return err
		}
		return fsutil.CreateFileIn(root, target, data, bindMountFileMode)
	})
	if err != nil {
		return err
	}
	for _, dir := range dirs {
		if err := fsutil.SyncDirIn(root, dir); err != nil {
			return err
		}
	}
	return nil
}

// errNotPublished means that ..data still points at the earlier version.
var errNotPublished = errors.New("update data symlink")

// publishVersion points ..data at the version of the directory src, removes the links of
// removedKeys and links every file in src. A key that cannot be linked does not stop the
// others. All access is scoped to mountPath with an os.Root.
func publishVersion(mountPath, src string, removedKeys []string) error {
	var keys []string
	current := map[string]bool{}
	err := filepath.WalkDir(src, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		key, err := filepath.Rel(src, path)
		keys = append(keys, key)
		current[key] = true
		return err
	})
	if err != nil {
		return fmt.Errorf("%w: %w", errNotPublished, err)
	}
	root, err := os.OpenRoot(mountPath)
	if err != nil {
		return fmt.Errorf("%w: %w", errNotPublished, err)
	}
	defer func() { _ = root.Close() }()

	// A copy that missed changes has links of keys that removedKeys does not name.
	if old, err := currentVersion(root); err == nil && old != filepath.Base(src) {
		removedKeys = append(versionKeys(root, old), removedKeys...)
	}
	if err := swingDataLink(root, filepath.Base(src)); err != nil {
		return fmt.Errorf("%w: %w", errNotPublished, err)
	}
	// Removed keys go first: a key can become the directory of another one.
	for _, key := range removedKeys {
		if key, ok := localKey(key); ok && !current[key] {
			removeKeySymlink(root, key)
		}
	}
	var errs []error
	for _, key := range keys {
		if err := linkKey(root, key); err != nil {
			errs = append(errs, fmt.Errorf("link %s: %w", key, err))
		}
	}
	return errors.Join(append(errs, fsutil.SyncDirIn(root, "."))...)
}

// swingDataLink points ..data at version. The rename replaces the old link at once.
func swingDataLink(root *os.Root, version string) error {
	tmp := dataSymlink + ".tmp"
	if err := root.RemoveAll(tmp); err != nil {
		return err
	}
	if err := root.Symlink(version, tmp); err != nil {
		return err
	}
	return root.Rename(tmp, dataSymlink)
}

// linkKey creates the symlink key → buildRelativeDataTarget(key).
func linkKey(root *os.Root, key string) error {
	// A parent can still be the link of an earlier key.
	for dir := filepath.Dir(key); dir != "."; dir = filepath.Dir(dir) {
		if info, err := root.Lstat(dir); err == nil && !info.IsDir() {
			if err := root.Remove(dir); err != nil {
				return err
			}
		}
	}
	// Bind-mount dirs need 0755 for non-root container traversal
	if err := root.MkdirAll(filepath.Dir(key), bindMountDirMode); err != nil { // #nosec G301 -- bind-mount targets must be world-traversable for non-root uid
		return err
	}
	// Remove any existing symlink/file at this path
	_ = root.Remove(key)
	return root.Symlink(buildRelativeDataTarget(filepath.ToSlash(key)), key)
}

// Limits for versionKeys. A container with a writable mount can add files to its copy.
const (
	maxVersionEntries = 10000
	maxVersionDepth   = 32
)

// versionKeys returns the keys of the files in the versioned directory version.
func versionKeys(root *os.Root, version string) []string {
	var keys []string
	left := maxVersionEntries
	dirs := []string{"."}
	for len(dirs) > 0 && left > 0 {
		dir := dirs[0]
		dirs = dirs[1:]
		entries, err := fsutil.ReadDirIn(root, filepath.Join(version, dir), left)
		if err != nil {
			continue
		}
		left -= len(entries)
		for _, entry := range entries {
			key := filepath.Join(dir, entry.Name())
			if !entry.IsDir() {
				keys = append(keys, key)
			} else if strings.Count(key, string(filepath.Separator)) < maxVersionDepth {
				dirs = append(dirs, key)
			}
		}
	}
	return keys
}

// removeKeySymlink removes the symlink of a key and the directories that are empty then.
func removeKeySymlink(root *os.Root, key string) {
	info, err := root.Lstat(key)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		return
	}
	for name := key; name != "."; name = filepath.Dir(name) {
		if err := root.Remove(name); err != nil {
			return
		}
	}
}

// createMainStructureFromData creates the main directory structure (versioned dir, files, ..data symlink, key symlinks)
// from the given data map (key->base64). Used by createVolumeMount, updateVolumeMount, and rehydration.
func (vmm *VolumeMountManager) createMainStructureFromData(mountPath string, dataObj map[string]any, vmType VolumeMountType, removedKeys []string) (versionDirName string, err error) {
	if err := os.MkdirAll(mountPath, dirMode(vmType)); err != nil {
		return "", fmt.Errorf("create mount directory: %w", err)
	}

	versionDirName = createVersionedDirectoryName()
	versionDir := filepath.Join(mountPath, versionDirName)
	if err := os.MkdirAll(versionDir, dirMode(vmType)); err != nil {
		return "", fmt.Errorf("create versioned directory: %w", err)
	}

	for key, value := range dataObj {
		valueStr, ok := value.(string)
		if !ok {
			continue
		}

		decodedContent, decodeErr := decodeBase64(valueStr)
		if decodeErr != nil {
			logging.LogError(moduleName, fmt.Sprintf("Error decoding base64 for key: %s", key), decodeErr)
			continue
		}

		name, ok := localKey(key)
		if !ok {
			logging.LogWarn(moduleName, fmt.Sprintf("Skipping key %q: not a valid path", key))
			continue
		}
		filePath := filepath.Join(versionDir, name)
		if err := os.MkdirAll(filepath.Dir(filePath), dirMode(vmType)); err != nil {
			return "", fmt.Errorf("create parent for %s: %w", key, err)
		}

		if err := os.WriteFile(filePath, []byte(decodedContent), fileMode(vmType)); err != nil {
			return "", fmt.Errorf("write file %s: %w", key, err)
		}

		if err := setFilePermissions(filePath, vmType); err != nil {
			logging.LogWarn(moduleName, fmt.Sprintf("Error setting file permissions for: %s: %v", key, err))
		}
	}

	if err := fsutil.SyncTree(versionDir); err != nil {
		return "", fmt.Errorf("sync versioned directory: %w", err)
	}

	if err := publishVersion(mountPath, versionDir, removedKeys); err != nil {
		return "", err
	}
	if err := fsutil.SyncDir(filepath.Dir(mountPath)); err != nil {
		return "", err
	}

	return versionDirName, nil
}

// replaceMainStructure writes a new version of a volume mount and deletes earlier ones.
func (vmm *VolumeMountManager) replaceMainStructure(mountPath string, dataObj map[string]any, vmType VolumeMountType, removedKeys []string) error {
	vmm.filesLock.Lock()
	defer vmm.filesLock.Unlock()
	if _, err := vmm.createMainStructureFromData(mountPath, dataObj, vmType, removedKeys); err != nil {
		return err
	}
	vmm.cleanupOldVersions(mountPath)
	return nil
}

func (vmm *VolumeMountManager) removeMainStructure(mountPath string) error {
	vmm.filesLock.Lock()
	defer vmm.filesLock.Unlock()
	return os.RemoveAll(mountPath)
}

// createVolumeMount creates a new volume mount
func (vmm *VolumeMountManager) createVolumeMount(vmMap map[string]any) {
	uuid, ok := vmMap["uuid"].(string)
	if !ok {
		uuid = ""
	}
	name, ok := vmMap["name"].(string)
	if !ok {
		name = ""
	}
	version, ok := vmMap["version"].(float64)
	if !ok {
		version = 0
	}
	dataObj, ok := vmMap["data"].(map[string]any)
	if !ok {
		dataObj = map[string]any{}
	}
	vmType := parseVolumeMountType(vmMap)

	logging.LogDebug(moduleName, fmt.Sprintf("Creating volume mount - UUID: %s, Name: %s, Version: %.0f, Type: %s",
		uuid, name, version, vmType))

	typeDir := getTypeDirectory(vmType)
	mountPath := filepath.Join(vmm.baseDirectory, typeDir, name)
	if err := vmm.replaceMainStructure(mountPath, dataObj, vmType, nil); err != nil {
		logging.LogError(moduleName, fmt.Sprintf("Error creating main structure: %v", err), err)
		return
	}

	// Compute checksum from the raw data payload (base64 values from controller)
	dataChecksumJSON, _ := json.Marshal(dataObj)
	dataChecksum := vmm.checksum(string(dataChecksumJSON))

	// Update index with new schema; store raw content (key->base64) for rehydration
	mountData := map[string]any{
		"name":          name,
		"type":          map[string]string{string(VolumeMountTypeSecret): "secret", string(VolumeMountTypeConfigMap): "configMap"}[string(vmType)],
		"version":       version,
		"checksum":      dataChecksum,
		"data":          dataObj,
		"microservices": []any{},
	}

	vmm.mountIndex[uuid] = mountData
	vmm.persistToStore()

	// Microservices can have a copy already, when the volume mount was removed and added
	// again, or when they started before it arrived.
	vmm.syncMicroserviceSymlinksUnsafe(name, vmType, nil)

	logging.LogDebug(moduleName, fmt.Sprintf("Volume mount created successfully: %s", uuid))
}

// updateVolumeMount updates an existing volume mount
func (vmm *VolumeMountManager) updateVolumeMount(vmMap map[string]any) {
	uuid, ok := vmMap["uuid"].(string)
	if !ok {
		uuid = ""
	}
	name, ok := vmMap["name"].(string)
	if !ok {
		name = ""
	}
	version, ok := vmMap["version"].(float64)
	if !ok {
		version = 0
	}
	dataObj, ok := vmMap["data"].(map[string]any)
	if !ok {
		dataObj = map[string]any{}
	}
	vmType := parseVolumeMountType(vmMap)

	logging.LogDebug(moduleName, fmt.Sprintf("Updating volume mount - UUID: %s, Name: %s, Version: %.0f, Type: %s",
		uuid, name, version, vmType))

	// Get current version from index
	currentMount, ok := vmm.mountIndex[uuid].(map[string]any)
	if ok {
		currentVersion, ok := currentMount["version"].(float64)
		if !ok {
			currentVersion = 0
		}
		if version <= currentVersion {
			logging.LogWarn(moduleName, fmt.Sprintf("Skipping update - new version %.0f not greater than current version %.0f",
				version, currentVersion))
			return
		}
	}

	// Get old keys for deletion
	oldKeys := make(map[string]bool)
	if currentMount != nil {
		if oldData, ok := currentMount["data"].(map[string]any); ok {
			for key := range oldData {
				oldKeys[key] = true
			}
		}
	}

	newKeys := make(map[string]bool)
	for key := range dataObj {
		newKeys[key] = true
	}

	// Find deleted keys
	var removedKeys []string
	for key := range oldKeys {
		if !newKeys[key] {
			removedKeys = append(removedKeys, key)
		}
	}

	typeDir := getTypeDirectory(vmType)
	mountPath := filepath.Join(vmm.baseDirectory, typeDir, name)
	if err := vmm.replaceMainStructure(mountPath, dataObj, vmType, removedKeys); err != nil {
		logging.LogError(moduleName, fmt.Sprintf("Error creating main structure: %v", err), err)
		return
	}

	// Get existing microservices list
	microservicesArray := []any{}
	if currentMount != nil {
		if ms, ok := currentMount["microservices"].([]any); ok {
			microservicesArray = ms
		}
	}

	// Compute checksum from the raw data payload (base64 values from controller)
	dataChecksumJSON, _ := json.Marshal(dataObj)
	dataChecksum := vmm.checksum(string(dataChecksumJSON))

	// Update index with new schema; store raw content (key->base64) for rehydration
	mountData := map[string]any{
		"name":          name,
		"type":          map[string]string{string(VolumeMountTypeSecret): "secret", string(VolumeMountTypeConfigMap): "configMap"}[string(vmType)],
		"version":       version,
		"checksum":      dataChecksum,
		"data":          dataObj,
		"microservices": microservicesArray,
	}

	vmm.mountIndex[uuid] = mountData
	vmm.persistToStore()

	// Sync symlinks in per-microservice directories to reflect the update.
	// ProcessVolumeMountChanges already holds indexLock; use Unsafe to avoid re-entrant deadlock.
	vmm.syncMicroserviceSymlinksUnsafe(name, vmType, removedKeys)

	logging.LogDebug(moduleName, fmt.Sprintf("Volume mount updated successfully: %s", uuid))
}

// deleteVolumeMount deletes a volume mount
func (vmm *VolumeMountManager) deleteVolumeMount(uuid string) {
	logging.LogDebug(moduleName, fmt.Sprintf("Deleting volume mount: %s", uuid))

	// Get mount info from index
	mountData, ok := vmm.mountIndex[uuid].(map[string]any)
	if !ok {
		logging.LogWarn(moduleName, fmt.Sprintf("Volume mount not found: %s", uuid))
		return
	}

	// Delete mount directory and files
	name, ok := mountData["name"].(string)
	if !ok {
		name = ""
	}
	typeStr, ok := mountData["type"].(string)
	if !ok {
		typeStr = ""
	}
	typeDir := secretsDir
	if typeStr == "configMap" {
		typeDir = configMapsDir
	}

	mountPath := filepath.Join(vmm.baseDirectory, typeDir, name)
	if _, err := os.Stat(mountPath); err == nil {
		if err := vmm.removeMainStructure(mountPath); err != nil {
			logging.LogError(moduleName, fmt.Sprintf("Error deleting mount directory: %s", mountPath), err)
		}
	}

	// Remove from index
	delete(vmm.mountIndex, uuid)

	// Remove from type cache
	vmm.typeCacheLock.Lock()
	delete(vmm.typeCache, name)
	vmm.typeCacheLock.Unlock()

	vmm.persistToStore()
	logging.LogDebug(moduleName, fmt.Sprintf("Volume mount deleted successfully: %s", uuid))
}

// cleanupOldVersions deletes every versioned directory except the one ..data points at.
func (vmm *VolumeMountManager) cleanupOldVersions(mountPath string) {
	current, err := os.Readlink(filepath.Join(mountPath, dataSymlink))
	if err != nil {
		logging.LogWarn(moduleName, fmt.Sprintf("Error reading data symlink: %s: %v", mountPath, err))
		return
	}
	entries, err := os.ReadDir(mountPath)
	if err != nil {
		logging.LogWarn(moduleName, fmt.Sprintf("Error reading mount path: %s: %v", mountPath, err))
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || !strings.HasPrefix(name, "..") || name == current {
			continue
		}
		versionPath := filepath.Join(mountPath, name)
		if err := os.RemoveAll(versionPath); err != nil {
			logging.LogWarn(moduleName, fmt.Sprintf("Error deleting old version: %s: %v", versionPath, err))
		}
	}
}

// getTypePrefix gets the type prefix for per-microservice directories
func getTypePrefix(vmType VolumeMountType) string {
	if vmType == VolumeMountTypeSecret {
		return "edgelet.iofog.org~secret"
	}
	return "edgelet.iofog.org~configmap"
}

// getMountPath gets the mount path for a microservice volume mount
func (vmm *VolumeMountManager) getMountPath(microserviceUUID, volumeName string, vmType VolumeMountType) string {
	typePrefix := getTypePrefix(vmType)
	return filepath.Join(vmm.baseDirectory, microservicesDir, microserviceUUID, "volumes", typePrefix, volumeName)
}

// PrepareMicroserviceVolumeMount prepares per-microservice volume mount directory with symlinks
func (vmm *VolumeMountManager) PrepareMicroserviceVolumeMount(microserviceUUID, volumeName string, vmType VolumeMountType) string {
	mountPath := vmm.getMountPath(microserviceUUID, volumeName, vmType)
	// Track microservice usage in index first, so that an update that arrives during the
	// copy is applied to this microservice too. Do it again afterwards, because the volume
	// itself can arrive during the copy.
	vmm.trackMicroserviceUsage(volumeName, microserviceUUID, true)
	vmm.prepareMountDir(mountPath, volumeName, vmType)
	vmm.trackMicroserviceUsage(volumeName, microserviceUUID, true)
	return mountPath
}

// prepareMountDir copies the current version of a volume mount to mountPath.
func (vmm *VolumeMountManager) prepareMountDir(mountPath, volumeName string, vmType VolumeMountType) {
	vmm.filesLock.Lock()
	defer vmm.filesLock.Unlock()

	// Slow path: create directory and copy files
	// Log error but don't fail container creation
	defer func() {
		if r := recover(); r != nil {
			logging.LogWarn(moduleName, fmt.Sprintf("Error in PrepareMicroserviceVolumeMount: %v", r))
		}
	}()

	// Atomic directory creation (handles race conditions)
	// Bind-mount targets use 0755 so non-root container processes can traverse
	if err := os.MkdirAll(mountPath, bindMountDirMode); err != nil { // #nosec G301 -- bind-mount targets must be world-traversable for non-root uid
		logging.LogWarn(moduleName, fmt.Sprintf("Error creating microservice mount directory: %v", err))
		return // The path is used anyway
	}

	// Calculate source path
	typeDir := getTypeDirectory(vmType)
	sourcePath := filepath.Join(vmm.baseDirectory, typeDir, volumeName)
	sourceDataLink := filepath.Join(sourcePath, dataSymlink)

	// Resolve the actual ..data symlink to get the real versioned directory
	sourceVersionedDirPath, err := filepath.EvalSymlinks(sourceDataLink)
	if err != nil {
		if !os.IsNotExist(err) {
			logging.LogWarn(moduleName, fmt.Sprintf("Source ..data symlink does not exist for: %s", volumeName))
		}
		return // The path is used anyway
	}

	// Get the versioned directory name (e.g., ..2025_12_30_15_00_00.123456789)
	versionedDirName := filepath.Base(sourceVersionedDirPath)

	// Fast path: skip if ..data already points to the correct versioned dir.
	// Still ensure both the mount directory and the versioned directory have 0755
	// permissions so that existing volumes created with the old 0700 mode are
	// migrated transparently (non-root container processes must be able to traverse).
	if mountDirReady(mountPath, versionedDirName) {
		return
	}

	// Copy the versioned directory to per-microservice directory (recursively)
	// Bind-mount files use bindMountFileMode so non-root containers can read both secrets and configmaps
	if err := copyVersionedDir(sourceVersionedDirPath, mountPath); err != nil {
		logging.LogWarn(moduleName, fmt.Sprintf("Error copying versioned directory: %v", err))
		return
	}

	// The files of an earlier version go once the new copy is complete
	if err := emptyMountDir(mountPath, versionedDirName); err != nil {
		logging.LogWarn(moduleName, fmt.Sprintf("Error removing earlier volume mount files: %v", err))
		return
	}

	// Point ..data at the copy and link its keys (supports nested paths like dir/subdir/file)
	if err := publishVersion(mountPath, sourceVersionedDirPath, nil); err != nil {
		logging.LogWarn(moduleName, fmt.Sprintf("Error linking volume mount files: %v", err))
	}
}

// trackMicroserviceUsage tracks microservice usage of volume mounts in index.
func (vmm *VolumeMountManager) trackMicroserviceUsage(volumeName, microserviceUUID string, add bool) {
	vmm.indexLock.Lock()
	defer vmm.indexLock.Unlock()
	vmm.trackMicroserviceUsageUnsafe(volumeName, microserviceUUID, add)
}

// trackMicroserviceUsageUnsafe is the lock-free variant of trackMicroserviceUsage.
// Caller must already hold indexLock (read or write).
func (vmm *VolumeMountManager) trackMicroserviceUsageUnsafe(volumeName, microserviceUUID string, add bool) {
	for uuid, mountDataValue := range vmm.mountIndex {
		mountData, ok := mountDataValue.(map[string]any)
		if !ok {
			continue
		}

		name, ok := mountData["name"].(string)
		if !ok {
			name = ""
		}
		if name != volumeName {
			continue
		}

		// Get existing microservices array
		microservicesArray := []any{}
		if ms, ok := mountData["microservices"].([]any); ok {
			microservicesArray = ms
		}

		// Check if microservice is already in list
		found := false
		for _, ms := range microservicesArray {
			if msStr, ok := ms.(string); ok && msStr == microserviceUUID {
				found = true
				break
			}
		}

		if add && !found {
			microservicesArray = append(microservicesArray, microserviceUUID)
		} else if !add && found {
			// Remove microservice from list
			newArray := []any{}
			for _, ms := range microservicesArray {
				if msStr, ok := ms.(string); ok && msStr != microserviceUUID {
					newArray = append(newArray, ms)
				}
			}
			microservicesArray = newArray
		}

		// Update mount data with new microservices list
		newMountData := make(map[string]any)
		for k, v := range mountData {
			newMountData[k] = v
		}
		newMountData["microservices"] = microservicesArray

		// Update index (using uuid to update the correct entry)
		vmm.mountIndex[uuid] = newMountData
		break
	}
}

// GetVolumeMountByName gets volume mount info by name
func (vmm *VolumeMountManager) GetVolumeMountByName(volumeName string) map[string]any {
	vmm.indexLock.RLock()
	defer vmm.indexLock.RUnlock()

	for _, mountDataValue := range vmm.mountIndex {
		mountData, ok := mountDataValue.(map[string]any)
		if !ok {
			continue
		}

		name, ok := mountData["name"].(string)
		if !ok {
			name = ""
		}
		if name == volumeName {
			return mountData
		}
	}
	return nil
}

// syncMicroserviceSymlinks syncs per-microservice symlinks when source volume mount is updated
func (vmm *VolumeMountManager) syncMicroserviceSymlinks(volumeName string, vmType VolumeMountType) {
	vmm.indexLock.Lock()
	defer vmm.indexLock.Unlock()
	vmm.syncMicroserviceSymlinksUnsafe(volumeName, vmType, nil)
}

// syncMicroserviceSymlinksUnsafe is the lock-free variant of syncMicroserviceSymlinks.
// Caller must already hold indexLock (read or write).
func (vmm *VolumeMountManager) syncMicroserviceSymlinksUnsafe(volumeName string, vmType VolumeMountType, removedKeys []string) {
	src, err := vmm.currentSource(volumeName, vmType)
	if err != nil {
		logging.LogWarn(moduleName, fmt.Sprintf("Error reading volume mount %s: %v", volumeName, err))
		return
	}
	for microserviceUUID, mountPath := range vmm.microserviceCopies(volumeName, vmType) {
		if err := vmm.syncMountDir(mountPath, src, removedKeys); err != nil {
			logging.LogWarn(moduleName, fmt.Sprintf("Error updating volume mount %s for microservice %s: %v", volumeName, microserviceUUID, err))
		}
	}
}

// mountDirReady reports whether mountPath already holds version.
func mountDirReady(mountPath, version string) bool {
	root, err := os.OpenRoot(mountPath)
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()

	_ = root.Chmod(".", bindMountDirMode) // #nosec G302 -- migrate legacy 0700 dirs
	if current, err := currentVersion(root); err != nil || current != version {
		return false
	}
	_ = root.Chmod(version, bindMountDirMode) // #nosec G302 -- migrate legacy 0700 dirs
	return true
}

// emptyMountDir removes everything in mountPath except the directory version.
func emptyMountDir(mountPath, version string) error {
	root, err := os.OpenRoot(mountPath)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	entries, err := os.ReadDir(mountPath)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() == version {
			continue
		}
		if err := root.RemoveAll(entry.Name()); err != nil {
			return err
		}
	}
	return nil
}

// syncMountDir brings the copy in mountPath to the version of the directory src.
func (vmm *VolumeMountManager) syncMountDir(mountPath, src string, removedKeys []string) error {
	vmm.filesLock.Lock()
	defer vmm.filesLock.Unlock()

	// Copy new versioned directory recursively, unless it is in use already
	if current, err := os.Readlink(filepath.Join(mountPath, dataSymlink)); err != nil || current != filepath.Base(src) {
		if err := copyVersionedDir(src, mountPath); err != nil {
			return fmt.Errorf("copy versioned directory: %w", err)
		}
	}
	err := publishVersion(mountPath, src, removedKeys)
	if !errors.Is(err, errNotPublished) {
		vmm.cleanupOldVersions(mountPath)
	}
	return err
}

// cleanupMicroserviceVolumesIndexUnsafe removes microserviceUUID from the mount index.
// Caller must hold indexLock (write). Does not touch the filesystem.
func (vmm *VolumeMountManager) cleanupMicroserviceVolumesIndexUnsafe(microserviceUUID string) {
	for _, mountDataValue := range vmm.mountIndex {
		mountData, ok := mountDataValue.(map[string]any)
		if !ok {
			continue
		}

		microservicesArray, ok := mountData["microservices"].([]any)
		if !ok {
			continue
		}

		for _, msValue := range microservicesArray {
			if msStr, ok := msValue.(string); ok && msStr == microserviceUUID {
				volumeName, ok := mountData["name"].(string)
				if !ok {
					volumeName = ""
				}
				vmm.trackMicroserviceUsageUnsafe(volumeName, microserviceUUID, false)
				break
			}
		}
	}
}

// CleanupMicroserviceVolumes cleans up per-microservice volume mount directories.
// Index updates are brief under indexLock; filesystem removal runs without the lock
// so concurrent Clear() filesystem cleanup cannot stall the process manager.
func (vmm *VolumeMountManager) CleanupMicroserviceVolumes(microserviceUUID string) {
	logging.LogDebug(moduleName, fmt.Sprintf("Cleaning up microservice volumes: %s", microserviceUUID))

	microservicePath := filepath.Join(vmm.baseDirectory, microservicesDir, microserviceUUID)
	if _, err := os.Stat(microservicePath); os.IsNotExist(err) {
		return
	}

	vmm.indexLock.Lock()
	vmm.cleanupMicroserviceVolumesIndexUnsafe(microserviceUUID)
	vmm.indexLock.Unlock()

	// An update must not write to a copy while it is deleted.
	vmm.filesLock.Lock()
	err := os.RemoveAll(microservicePath)
	vmm.filesLock.Unlock()
	if err != nil {
		logging.LogWarn(moduleName, fmt.Sprintf("Error deleting microservice volume directory: %v", err))
	}

	logging.LogDebug(moduleName, fmt.Sprintf("Microservice volumes cleaned up: %s", microserviceUUID))
}

// parseRunAsUser parses "uid" or "uid:gid" and returns (uid, gid).
// If gid is omitted, gid equals uid. Returns (-1, -1) on parse failure.
func parseRunAsUser(s string) (int, int) {
	s = strings.TrimSpace(s)
	if s == "" {
		return -1, -1
	}
	parts := strings.SplitN(s, ":", 2)
	uid, err := strconv.ParseInt(parts[0], 10, 0)
	if err != nil || uid < 0 {
		return -1, -1
	}
	gid := uid
	if len(parts) == 2 {
		gid, err = strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 0)
		if err != nil || gid < 0 {
			return -1, -1
		}
	}
	return int(uid), int(gid)
}

// ResolveHostPath resolves the absolute host-filesystem path that should be
// bind-mounted into a container for the given volume mapping entry.
//
// For VOLUME_MOUNT type (isVolumeMount == true):
//   - Parses hostDestination as "volumeName" or "volumeName/keyName"
//   - Calls PrepareMicroserviceVolumeMount to create the per-microservice
//     directory tree with versioned data and key symlinks
//   - If a key is specified, appends it to the mount path and resolves any
//     symlinks so that the container gets the real file path
//
// For any non-absolute path (VOLUME named volumes, controller omitting type, etc.):
//   - Private: <diskDirectory>/volumes/data/<uuid>/<name>
//   - Shared: <diskDirectory>/volumes/shared/<name> (same bind for every consumer)
//   - The runtime always receives a writable absolute bind source. Docker and
//     Podman must not treat the volume name as a node-global named volume.
//
// For absolute paths (BIND and explicit host paths):
//   - Returns hostDestination unchanged. scope is ignored.
//
// This is the engine-agnostic equivalent of docker.ResolveVolumeMountPath and
// should be called by every container engine implementation before passing
// mounts to the runtime.
//
// runAsUser is optional; when non-nil and non-empty, private VOLUME dirs are
// chown'd to uid:gid for non-root container access. When runAsUser is empty,
// private VOLUME dirs get 0777. Shared dirs are chowned (or chmod'd) only when
// mkdir created them, so a second consumer cannot steal ownership.
func (vmm *VolumeMountManager) ResolveHostPath(microserviceUUID, hostDestination string, isVolumeMount bool, runAsUser *string, scope string) (string, error) {
	if isVolumeMount {
		var volumeName, keyName string
		slashIdx := strings.Index(hostDestination, "/")
		if slashIdx > 0 {
			volumeName = hostDestination[:slashIdx]
			keyName = hostDestination[slashIdx+1:]
		} else {
			volumeName = hostDestination
		}

		vmType := vmm.GetVolumeMountType(volumeName)
		if vmType == "" {
			// Default to Secret (safer) when type is not in cache, matching Docker's
			// volume.go fallback behavior. A secret with 0600 files is more restrictive
			// than a configMap with 0644 files, avoiding accidental over-permissioning.
			vmType = VolumeMountTypeSecret
		}

		mountPath := vmm.PrepareMicroserviceVolumeMount(microserviceUUID, volumeName, vmType)

		if keyName != "" {
			return ResolveKeyPath(mountPath, keyName)
		}

		return mountPath, nil
	}

	// Any remaining non-absolute path must be turned into an absolute host path.
	// This covers:
	//   - VOLUME-type named volumes (private per UUID, or shared by name)
	//   - Mappings whose "type" field was omitted by the controller (zero value "")
	//   - Relative BIND paths (unusual, but must not reach the runtime as-is)
	// A persistent directory is created so the container always gets a real,
	// writable bind-mount source instead of a path relative to the runtime's
	// internal state directory.
	if !filepath.IsAbs(hostDestination) {
		shared := strings.TrimSpace(scope) == models.VolumeScopeShared
		var dir string
		if shared {
			dir = filepath.Join(vmm.baseDirectory, persistentSharedDir, hostDestination)
		} else {
			dir = filepath.Join(vmm.baseDirectory, persistentDataDir, microserviceUUID, hostDestination)
		}
		_, statErr := os.Stat(dir)
		created := os.IsNotExist(statErr)
		mkdirErr := os.MkdirAll(dir, bindMountDirMode) // #nosec G301 -- bind-mount targets must be world-traversable for non-root uid
		if mkdirErr != nil {
			logging.LogWarn(moduleName, fmt.Sprintf("cannot create volume dir %s: %v", dir, mkdirErr))
			created = false
		}
		applyPersistentVolumeDirAccess(dir, runAsUser, shared, created)
		return dir, nil
	}

	return hostDestination, nil
}

// ResolveKeyPath returns the path of a key in the versioned directory of a prepared
// volume mount, so that the runtime gets a concrete path rather than a symlink. The path
// of a key that does not exist is returned as well.
func ResolveKeyPath(mountPath, key string) (string, error) {
	name, ok := localKey(key)
	if !ok {
		return "", fmt.Errorf("volume mount key %q is not a valid path", key)
	}
	root, err := os.OpenRoot(mountPath)
	if err != nil {
		return "", fmt.Errorf("open volume mount: %w", err)
	}
	defer func() { _ = root.Close() }()

	version, err := currentVersion(root)
	if err != nil && !os.IsNotExist(err) {
		return "", fmt.Errorf("volume mount key %q: %w", key, err)
	}
	path := version // empty if the volume mount has no files yet
	for part := range strings.SplitSeq(filepath.ToSlash(name), "/") {
		path = filepath.Join(path, part)
		info, err := root.Lstat(path)
		if os.IsNotExist(err) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("volume mount key %q: %w", key, err)
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return "", fmt.Errorf("volume mount key %q is not a regular file", key)
		}
	}
	return filepath.Join(mountPath, version, name), nil
}

func applyPersistentVolumeDirAccess(dir string, runAsUser *string, shared, created bool) {
	if shared && !created {
		return
	}
	if runAsUser != nil && *runAsUser != "" {
		uid, gid := parseRunAsUser(*runAsUser)
		if uid >= 0 {
			if chownErr := os.Chown(dir, uid, gid); chownErr != nil {
				logging.LogWarn(moduleName, fmt.Sprintf("cannot chown volume dir %s to %d:%d: %v", dir, uid, gid, chownErr))
			}
		}
		return
	}
	// RunAsUser empty: make non-root accessible by default (0777).
	// #nosec G302 -- intentional for VOLUME dirs when runAsUser unset
	if chmodErr := os.Chmod(dir, 0777); chmodErr != nil {
		logging.LogWarn(moduleName, fmt.Sprintf("cannot chmod volume dir %s: %v", dir, chmodErr))
	}
}

// clearWalk removes rebuildable volume-mount artifacts under baseDir.
// volumes/data and volumes/shared are left in place so persistent VOLUME
// directories remount after deprovision or re-provision.
func (vmm *VolumeMountManager) clearWalk(baseDir string) {
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return
	}
	skip := persistentVolumeDirSkip()
	for _, entry := range entries {
		if _, ok := skip[entry.Name()]; ok {
			continue
		}
		path := filepath.Join(baseDir, entry.Name())
		if err := os.RemoveAll(path); err != nil { // #nosec G122 -- child of controlled baseDir
			logging.LogWarn(moduleName, fmt.Sprintf("Error deleting: %s: %v", path, err))
		}
	}
}

// clearVolumeMountStateLocked resets persisted and in-memory volume mount state.
// Caller must hold indexLock (write). Does not touch the filesystem.
func (vmm *VolumeMountManager) clearVolumeMountStateLocked() {
	if db := store.GetInstance(); db.Conn() != nil {
		if err := db.ClearAllControllerVolumeMounts(); err != nil {
			logging.LogError(moduleName, "Error clearing volume mounts from SQLite", err)
		}
	}

	vmm.mountIndex = make(map[string]any)
	vmm.typeCacheLock.Lock()
	vmm.typeCache = make(map[string]VolumeMountType)
	vmm.typeCacheLock.Unlock()

	statusreporter.GetInstance().UpdateVolumeMountManagerStatus(0, time.Now().UnixMilli())
}

// Clear clears volume-mount index plus secrets, configMaps, and microservice
// staging. It does not walk volumes/data or volumes/shared.
func (vmm *VolumeMountManager) Clear() error {
	logging.LogDebug(moduleName, "Start clearing volume mounts")

	vmm.indexLock.Lock()
	vmm.clearVolumeMountStateLocked()
	vmm.indexLock.Unlock()

	// Filesystem cleanup is intentionally outside indexLock so PM
	// CleanupMicroserviceVolumes can update the index during deprovision.
	if _, err := os.Stat(vmm.baseDirectory); err == nil {
		vmm.clearWalk(vmm.baseDirectory)
		// Retry once after a short sleep to handle races with slow container unmounts
		time.Sleep(100 * time.Millisecond)
		vmm.clearWalk(vmm.baseDirectory)
	}

	logging.LogDebug(moduleName, "Finished clearing volume mounts")
	return nil
}

// ClearControllerArtifacts clears controller-origin volume-mount artifacts
// (secrets and configMaps) while preserving volumes/data and volumes/shared.
func (vmm *VolumeMountManager) ClearControllerArtifacts() error {
	logging.LogDebug(moduleName, "Start clearing controller volume-mount artifacts")

	vmm.indexLock.Lock()
	vmm.clearVolumeMountStateLocked()
	vmm.indexLock.Unlock()

	skip := persistentVolumeDirSkip()
	for _, dirName := range []string{secretsDir, configMapsDir} {
		if _, ok := skip[dirName]; ok {
			continue
		}
		dirPath := filepath.Join(vmm.baseDirectory, dirName)
		if err := os.RemoveAll(dirPath); err != nil {
			logging.LogWarn(moduleName, fmt.Sprintf("Error deleting controller artifact directory %s: %v", dirPath, err))
		}
	}

	logging.LogDebug(moduleName, "Finished clearing controller volume-mount artifacts")
	return nil
}
