//go:build linux && !cgo

package data

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/eclipse-iofog/edgelet/internal/constants"
	"github.com/eclipse-iofog/edgelet/internal/utils/fsutil"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
	"github.com/eclipse-iofog/edgelet/pkg/datadir"
	"github.com/eclipse-iofog/edgelet/pkg/dataverify"
	"github.com/eclipse-iofog/edgelet/pkg/flock"
	"github.com/eclipse-iofog/edgelet/pkg/untar"
)

var (
	dataLogger = logging.NewModuleLogger("Data")

	extractDir   string
	extractDirMu sync.RWMutex
)

// ExtractDir returns the directory containing extracted bundle content.
func ExtractDir() string {
	extractDirMu.RLock()
	defer extractDirMu.RUnlock()
	return extractDir
}

// ExtractBundle unpacks the embedded zstd bundle when needed and returns the content directory.
func ExtractBundle(dataDir string) (string, error) {
	return extract(dataDir)
}

// lockBundles waits until no other process prepares the runtime files, and
// returns the function that lets the next one in.
func lockBundles(dataDir string) (func(), error) {
	root, err := datadir.BundleRoot(dataDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(root, 0755); err != nil {
		return nil, fmt.Errorf("mkdir data root: %w", err)
	}
	lockFile := filepath.Join(root, ".lock")
	dataLogger.Debugf("Acquiring lock file %s", lockFile)
	lock, err := flock.Acquire(lockFile)
	if err != nil {
		return nil, fmt.Errorf("acquire extract lock: %w", err)
	}
	return func() { _ = flock.Release(lock) }, nil
}

// EnsureExtracted unpacks the embedded zstd bundle (if needed), verifies bin/,
// installs runtime auxiliaries to stable paths, and prepares CNI + pause image.
func EnsureExtracted() error {
	dir, err := prepareRuntimeFiles("", "/")
	if err != nil {
		return err
	}
	if err := prependRuntimePath(dir); err != nil {
		return fmt.Errorf("prepend runtime PATH: %w", err)
	}
	if err := loadKernelModules(dir); err != nil {
		dataLogger.Warnf("Failed to load kernel modules (non-fatal): %v", err)
	}
	pruneStaleBundles("")
	return nil
}

// prepareRuntimeFiles extracts the bundle and installs its files below
// hostRoot. The daemon and the data-plane service do this at the same time
// when they start together, so one waits for the other.
func prepareRuntimeFiles(dataDir, hostRoot string) (string, error) {
	unlock, err := lockBundles(dataDir)
	if err != nil {
		return "", err
	}
	defer unlock()

	dir, err := extractLocked(dataDir)
	if err != nil {
		return "", err
	}
	if err := installFromBundle(dir, hostRoot); err != nil {
		return "", err
	}
	if err := pinLegacyIptablesAux(filepath.Join(dir, "bin")); err != nil {
		return "", fmt.Errorf("pin legacy iptables aux: %w", err)
	}
	return dir, nil
}

// getAssetAndDir returns the embedded zstd asset name and the authoritative bundle
// directory data/<sha256-prefix>/.
func getAssetAndDir(dataDir string) (string, string, error) {
	names := AssetNames()
	if len(names) == 0 {
		return "", "", errors.New("no embedded data bundle found (run scripts/package-data before building full profile)")
	}
	asset := names[len(names)-1]
	root, err := datadir.BundleRoot(dataDir)
	if err != nil {
		return "", "", err
	}
	hash := strings.SplitN(filepath.Base(asset), ".", 2)[0]
	dir := filepath.Join(root, hash)
	return asset, dir, nil
}

func resolveCurrentBundle(dataDir string) (string, error) {
	root, err := datadir.BundleRoot(dataDir)
	if err != nil {
		return "", err
	}
	current := filepath.Join(root, "current")
	target, err := os.Readlink(current)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(root, target)
	}
	if !isBundleReady(target) {
		return "", fmt.Errorf("current bundle not ready at %s", target)
	}
	return target, nil
}

func installedBundleHash(dataDir string) (string, error) {
	dir, err := resolveCurrentBundle(dataDir)
	if err != nil {
		return "", err
	}
	return filepath.Base(filepath.Clean(dir)), nil
}

// bundleHashMatchesInstalled reports whether the current symlink targets wantHash.
// An empty wantHash means the running binary has no embedded bundle (tests/dev);
// in that case any ready current bundle is accepted.
func bundleHashMatchesInstalled(dataDir, wantHash string) bool {
	if wantHash == "" {
		return true
	}
	have, err := installedBundleHash(dataDir)
	if err != nil {
		return false
	}
	return have == wantHash
}

// promoteCurrentBundle rotates data/current into data/previous and symlinks current at dir
// (authoritative embed-hash tree). Refreshes stable data/cni symlinks.
func promoteCurrentBundle(dataDir, dir string) error {
	root, err := datadir.BundleRoot(dataDir)
	if err != nil {
		return err
	}
	currentSymlink := filepath.Join(root, "current")
	if target, err := os.Readlink(currentSymlink); err == nil {
		if !filepath.IsAbs(target) {
			target = filepath.Join(root, target)
		}
		absDir, err := filepath.Abs(dir)
		if err != nil {
			return err
		}
		if filepath.Clean(target) == filepath.Clean(absDir) {
			return setupStableCNIDir(root, dir)
		}
	}

	previousSymlink := filepath.Join(root, "previous")
	if _, err := os.Lstat(currentSymlink); err == nil {
		if err := os.Rename(currentSymlink, previousSymlink); err != nil {
			return fmt.Errorf("rotate current symlink: %w", err)
		}
	}
	if err := os.Symlink(dir, currentSymlink); err != nil {
		return fmt.Errorf("create current symlink: %w", err)
	}
	return setupStableCNIDir(root, dir)
}

func logBundleHashMismatchIfNeeded(dataDir, wantHash string) {
	if wantHash == "" {
		return
	}
	have, err := installedBundleHash(dataDir)
	if err != nil || have == wantHash {
		return
	}
	dataLogger.Infof("Embedded bundle hash mismatch (installed=%s embedded=%s); re-extracting", have, wantHash)
}

// tryUseAuthoritativeBundle uses data/<embed-hash>/ when ready.
// It synchronizes current/previous/cni to that tree and returns it for exec/runtime resolution.
func tryUseAuthoritativeBundle(dataDir, wantHash, dir string) (string, bool, error) {
	if reason := bundleReadyReason(dir); reason != "" {
		return "", false, nil
	}
	logBundleHashMismatchIfNeeded(dataDir, wantHash)
	if err := promoteCurrentBundle(dataDir, dir); err != nil {
		return "", false, err
	}
	setExtractDir(dir)
	return dir, true, nil
}

// extract is extractLocked for a caller that does not hold the lock.
func extract(dataDir string) (string, error) {
	unlock, err := lockBundles(dataDir)
	if err != nil {
		return "", err
	}
	defer unlock()
	return extractLocked(dataDir)
}

// extractLocked unpacks the embedded bundle when needed. Selection: the running thin
// binary's embed hash names the authoritative directory; data/current is updated on promote only.
func extractLocked(dataDir string) (string, error) {
	wantHash := EmbeddedBundleHash()
	if wantHash == "" {
		if dir, err := resolveCurrentBundle(dataDir); err == nil {
			setExtractDir(dir)
			return dir, nil
		}
		return "", errors.New("no embedded data bundle found (run scripts/package-data before building full profile)")
	}

	asset, dir, err := getAssetAndDir(dataDir)
	if err != nil {
		return "", err
	}

	if bundleDir, ok, err := tryUseAuthoritativeBundle(dataDir, wantHash, dir); err != nil {
		return "", err
	} else if ok {
		return bundleDir, nil
	} else if reason := bundleReadyReason(dir); reason != "" {
		dataLogger.Infof("Embed bundle not ready at %s: %s", dir, reason)
	}

	logBundleHashMismatchIfNeeded(dataDir, wantHash)

	root, err := datadir.BundleRoot(dataDir)
	if err != nil {
		return "", err
	}

	dataLogger.Infof("Preparing data dir %s", dir)

	names := AssetNames()
	if len(names) == 0 {
		return "", fmt.Errorf("embedded bundle unavailable and runtime not extracted at %s", dir)
	}

	content, err := Asset(asset)
	if err != nil {
		return "", fmt.Errorf("load embedded asset: %w", err)
	}

	tempDest := dir + "-tmp"
	_ = os.RemoveAll(tempDest)
	defer os.RemoveAll(tempDest)

	if err := untar.Untar(bytes.NewReader(content), tempDest); err != nil {
		return "", fmt.Errorf("untar bundle: %w", err)
	}
	if err := dataverify.Verify(filepath.Join(tempDest, "bin")); err != nil {
		return "", fmt.Errorf("verify extracted bin: %w", err)
	}
	// The next start only checks that the files exist, so they must be on disk
	// before the directory gets its final name.
	if err := fsutil.SyncTree(tempDest); err != nil {
		return "", fmt.Errorf("sync extracted bundle: %w", err)
	}

	if st, err := os.Stat(dir); err == nil && st.IsDir() {
		if isBundleReady(dir) {
			dataLogger.Debugf("Reusing ready embed bundle at %s", dir)
			if err := promoteCurrentBundle(dataDir, dir); err != nil {
				return "", err
			}
			setExtractDir(dir)
			return dir, nil
		}
		dataLogger.Infof("Replacing incomplete embed bundle at %s", dir)
		if err := os.RemoveAll(dir); err != nil {
			return "", fmt.Errorf("remove incomplete bundle dir: %w", err)
		}
	}

	if err := os.Rename(tempDest, dir); err != nil {
		return "", fmt.Errorf("rename extracted bundle: %w", err)
	}
	if err := fsutil.SyncDir(root); err != nil {
		return "", fmt.Errorf("sync data root: %w", err)
	}

	if err := promoteCurrentBundle(dataDir, dir); err != nil {
		return "", err
	}

	setExtractDir(dir)
	return dir, nil
}

func bundleReadyReason(dir string) string {
	binDir := filepath.Join(dir, "bin")
	if err := dataverify.VerifyFatRuntime(filepath.Join(binDir, dataverify.FatRuntimeName)); err != nil {
		return fmt.Sprintf("fat runtime: %v", err)
	}
	if _, err := os.Stat(filepath.Join(binDir, shimBinaryName)); err != nil {
		return "missing " + shimBinaryName
	}
	if err := dataverify.VerifyNetAux(binDir); err != nil {
		return fmt.Sprintf("net aux: %v", err)
	}
	return ""
}

func isBundleReady(dir string) bool {
	return bundleReadyReason(dir) == ""
}

const (
	shimBinaryName = "containerd-shim-runc-v2"
	hostLinkDir    = "/usr/local/bin"
)

// hostBinDirs is where packages of the host install their programs.
var hostBinDirs = []string{"/usr/sbin", "/usr/bin", "/sbin", "/bin"}

const legacyIptablesTarget = "xtables-legacy-multi"

func pinLegacyIptablesAux(binDir string) error {
	legacyBin := filepath.Join(binDir, "aux", legacyIptablesTarget)
	if _, err := os.Stat(legacyBin); err != nil {
		return fmt.Errorf("stat %s: %w", legacyIptablesTarget, err)
	}
	iptablesLink := filepath.Join(binDir, "aux", "iptables")
	currentTarget, err := os.Readlink(iptablesLink)
	if err != nil {
		if !os.IsNotExist(err) {
			return fmt.Errorf("read aux/iptables symlink: %w", err)
		}
	} else if currentTarget == legacyIptablesTarget {
		return nil
	}
	dataLogger.Infof("Repairing aux/iptables symlink (was %q, want %s)", currentTarget, legacyIptablesTarget)
	if err := os.Remove(iptablesLink); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove aux/iptables: %w", err)
	}
	if err := os.Symlink(legacyIptablesTarget, iptablesLink); err != nil {
		return fmt.Errorf("symlink aux/iptables: %w", err)
	}
	return nil
}

func setExtractDir(dir string) {
	extractDirMu.Lock()
	extractDir = dir
	extractDirMu.Unlock()
}

func setupStableCNIDir(root, dir string) error {
	cniPath := filepath.Join(root, "cni")
	cniBin := filepath.Join(dir, "bin", "cni")
	if err := os.MkdirAll(cniPath, 0755); err != nil {
		return fmt.Errorf("mkdir stable cni dir: %w", err)
	}
	_ = os.Remove(filepath.Join(cniPath, "cni"))
	if err := os.Symlink(cniBin, filepath.Join(cniPath, "cni")); err != nil {
		return fmt.Errorf("symlink cni multicall: %w", err)
	}

	ents, err := os.ReadDir(filepath.Join(dir, "bin"))
	if err != nil {
		return fmt.Errorf("read extracted bin: %w", err)
	}
	for _, ent := range ents {
		info, err := ent.Info()
		if err != nil || info.Mode()&fs.ModeSymlink == 0 {
			continue
		}
		target, err := os.Readlink(filepath.Join(dir, "bin", ent.Name()))
		if err != nil || target != "cni" {
			continue
		}
		src := filepath.Join(cniPath, ent.Name())
		if info, err := os.Lstat(src); err == nil && info.Mode()&fs.ModeSymlink == 0 {
			continue
		}
		_ = os.Remove(src)
		if err := os.Symlink(cniBin, src); err != nil {
			return fmt.Errorf("symlink cni plugin %s: %w", ent.Name(), err)
		}
	}
	return nil
}

func installFromBundle(dir, hostRoot string) error {
	binDir := filepath.Join(dir, "bin")
	installDir := filepath.Join(hostRoot, constants.EdgeletContainerdBinDir)
	if err := os.MkdirAll(installDir, 0755); err != nil {
		return fmt.Errorf("create bin dir: %w", err)
	}

	for _, name := range []string{shimBinaryName, "crun"} {
		if err := installBinary(filepath.Join(binDir, name), filepath.Join(installDir, name)); err != nil {
			return fmt.Errorf("install %s: %w", name, err)
		}
	}
	releaseShimLink(hostRoot)
	linkToPath(filepath.Join(installDir, "crun"), filepath.Join(hostRoot, hostLinkDir, "crun"))

	if err := installCNIPlugins(binDir, filepath.Join(hostRoot, constants.EdgeletCNIPluginsDir)); err != nil {
		return err
	}
	if err := loadCNIConfig(hostRoot); err != nil {
		return err
	}
	return installPauseImage(dir, filepath.Join(hostRoot, constants.EdgeletContainerdImagesDir))
}

func installCNIPlugins(binDir, pluginsDir string) error {
	if err := os.MkdirAll(pluginsDir, 0755); err != nil {
		return fmt.Errorf("create CNI plugins dir: %w", err)
	}
	plugins := []string{"bridge", "host-local", "portmap", "loopback"}
	for _, name := range plugins {
		src := filepath.Join(binDir, name)
		dest := filepath.Join(pluginsDir, name)
		if err := installPluginLink(src, dest); err != nil {
			return fmt.Errorf("install CNI plugin %s: %w", name, err)
		}
	}
	return nil
}

func installPluginLink(src, dest string) error {
	_ = os.Remove(dest)
	return os.Symlink(src, dest)
}

func loadCNIConfig(hostRoot string) error {
	systemDir := filepath.Join(hostRoot, constants.DefaultSystemCNIConfDir)
	for _, dir := range []string{
		filepath.Join(hostRoot, constants.EdgeletCNIConfDir),
		systemDir,
	} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("create CNI conf dir %s: %w", dir, err)
		}
	}
	if err := writeAndSymlinkCNIConfig(
		generateManagedCNIConfig(),
		filepath.Join(hostRoot, constants.EdgeletCNIConfigFile),
		filepath.Join(systemDir, constants.DefaultCNIConfigName),
	); err != nil {
		return err
	}
	dataLogger.Infof("Single-bridge CNI config written")
	return nil
}

func writeAndSymlinkCNIConfig(cfg map[string]any, targetPath, systemLink string) error {
	cniConfig, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal CNI config: %w", err)
	}
	if err := os.WriteFile(targetPath, cniConfig, 0644); err != nil {
		return fmt.Errorf("write CNI config file: %w", err)
	}
	if systemLink != "" {
		_ = os.Remove(systemLink)
		if err := os.Symlink(targetPath, systemLink); err != nil && !os.IsExist(err) {
			return fmt.Errorf("symlink CNI config %s: %w", systemLink, err)
		}
	}
	return nil
}

func installPauseImage(dir, imagesDir string) error {
	src := filepath.Join(dir, "images", "pause.tar.gz")
	if _, err := os.Stat(src); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("stat pause image: %w", err)
	}
	if err := os.MkdirAll(imagesDir, 0755); err != nil {
		return fmt.Errorf("create images dir: %w", err)
	}
	dest := filepath.Join(imagesDir, "pause.tar.gz")
	return copyFileIfChanged(src, dest, 0644)
}

func installBinary(src, dest string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return fmt.Errorf("read %s: %w", src, err)
	}
	return extractBinary(data, dest)
}

// releaseShimLink undoes the link that earlier versions put in /usr/local/bin.
// Another containerd on the host, such as the one of Docker, finds that link
// before its own shim, and the two do not always work together. The embedded
// containerd runs its shim by absolute path and needs no link.
//
// Where the host has a shim of its own, the link is pointed at it instead of
// removed: a running containerd keeps the path of the link in memory, and also
// in the state of its containers. Where a containerd has no other shim, the link
// stays: an earlier version may have put it in the place of that shim.
func releaseShimLink(hostRoot string) {
	link := filepath.Join(hostRoot, hostLinkDir, shimBinaryName)
	own := filepath.Join(hostRoot, constants.EdgeletContainerdBinDir, shimBinaryName)
	if target, err := os.Readlink(link); err != nil || target != own {
		return
	}
	ownInfo, _ := os.Stat(own)
	for _, dir := range hostBinDirs {
		hostShim := filepath.Join(hostRoot, dir, shimBinaryName)
		if st := statExecutable(hostShim); st == nil || os.SameFile(st, ownInfo) {
			continue
		}
		if err := replaceLink(hostShim, link); err != nil {
			dataLogger.Warnf("Could not point %s to %s (non-fatal): %v", link, hostShim, err)
			return
		}
		dataLogger.Infof("Pointed %s to the shim of the host, %s", link, hostShim)
		return
	}
	for _, dir := range append([]string{hostLinkDir}, hostBinDirs...) {
		if hostContainerd := filepath.Join(hostRoot, dir, "containerd"); statExecutable(hostContainerd) != nil {
			dataLogger.Warnf("%s has no shim of its own and may use the one of Edgelet. If its containers do not start, delete %s and install its containerd-shim-runc-v2 again", hostContainerd, link)
			return
		}
	}
	if err := os.Remove(link); err != nil {
		dataLogger.Warnf("Could not remove %s (non-fatal): %v", link, err)
		return
	}
	dataLogger.Infof("Removed the link %s", link)
}

// statExecutable returns nil when path is not an executable file.
func statExecutable(path string) os.FileInfo {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() || st.Mode()&0111 == 0 {
		return nil
	}
	return st
}

// replaceLink swaps the link in one step, so that it is never missing.
func replaceLink(target, link string) error {
	tmp := link + ".edgelet-tmp"
	_ = os.Remove(tmp)
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, link); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// linkToPath links src into the PATH of the host. It keeps a file or link that
// is already there.
func linkToPath(src, link string) {
	if err := os.Symlink(src, link); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			dataLogger.Warnf("Could not symlink %s to %s (non-fatal): %v", link, src, err)
		}
		return
	}
	dataLogger.Debugf("Linked %s -> %s", link, src)
}

func loadKernelModules(bundleDir string) error {
	modules := []string{
		"overlay",
		"br_netfilter",
		"ip_tables",
		"iptable_filter",
		"iptable_nat",
		"nf_conntrack",
	}

	modprobe := "modprobe"
	if bundled := bundleModprobePath(bundleDir); bundled != "" {
		modprobe = bundled
	}

	var firstErr error
	for _, mod := range modules {
		if err := exec.Command(modprobe, mod).Run(); err != nil {
			dataLogger.Debugf("modprobe %s: %v", mod, err)
			if firstErr == nil {
				firstErr = fmt.Errorf("modprobe %s: %w", mod, err)
			}
		}
	}

	if err := os.WriteFile("/proc/sys/net/ipv4/ip_forward", []byte("1"), 0644); err != nil {
		dataLogger.Debugf("Failed to enable IP forwarding: %v", err)
	}

	return firstErr
}

func extractBinary(data []byte, destFile string) error {
	if existing, err := os.ReadFile(destFile); err == nil {
		if bytes.Equal(existing, data) {
			dataLogger.Debugf("Binary already up-to-date, skipping rewrite: %s", destFile)
			return nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read existing %s: %w", destFile, err)
	}

	tmpFile := destFile + ".tmp"
	if err := os.WriteFile(tmpFile, data, 0755); err != nil { // #nosec G306 -- binaries need execute permission
		return fmt.Errorf("write temp %s: %w", tmpFile, err)
	}
	if err := os.Rename(tmpFile, destFile); err != nil {
		_ = os.Remove(tmpFile)
		return fmt.Errorf("replace %s with temp binary: %w", destFile, err)
	}
	return nil
}

func copyFileIfChanged(src, dest string, perm os.FileMode) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return fmt.Errorf("read %s: %w", src, err)
	}
	if existing, err := os.ReadFile(dest); err == nil && bytes.Equal(existing, data) {
		return nil
	}
	tmp := dest + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return fmt.Errorf("write temp %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("replace %s: %w", dest, err)
	}
	return nil
}
